package topology

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// The monitored entity types, by the spec's public keys. The first seven
// travel on the access stream: users, groups, permissions, tokens and
// projects as their own types, and the access module's environments as
// environments and roles, the global roles they hold. The project-scoped
// types travel inside their projects, so they report nothing of their own.
const (
	TypeUsers            = "users"
	TypeGroups           = "groups"
	TypePermissions      = "permissions"
	TypeTokens           = "tokens"
	TypeProjects         = "projects"
	TypeEnvironments     = "environments"
	TypeRoles            = "roles"
	TypeProjectGroups    = "projectGroups"
	TypeProjectUsers     = "projectUsers"
	TypeProjectResources = "projectResources"
)

// monitoredTypes are the types the summary always counts, and systemTypes
// those it adds with show_system_entities, each in the spec's order.
var (
	monitoredTypes = []string{TypeUsers, TypeGroups, TypePermissions, TypeTokens, TypeProjects, TypeEnvironments, TypeRoles}
	systemTypes    = []string{TypeProjectGroups, TypeProjectUsers, TypeProjectResources}
)

// SyncStatus is one entity's delivery to one target, or, for an entity,
// the worst of its targets'.
type SyncStatus string

// The statuses (decision 0025, "Topology and monitoring"). The spec's
// "sent" is never reported: an entry sent and not acknowledged is
// in_progress, the only state 7.x filters and counts it under [I].
const (
	StatusSuccess    SyncStatus = "success"
	StatusFailure    SyncStatus = "failure"
	StatusInProgress SyncStatus = "in_progress"
	StatusPending    SyncStatus = "pending"
)

// TargetStatus is one entity's delivery from this instance to one site.
type TargetStatus struct {
	Source, SourceName string
	Target, TargetName string
	Status             SyncStatus
	// Description is the cursor's delivery error for a failure.
	Description string
	// Modified is when the status was last known to change: the target's
	// last delivery once something was sent to it, else the entity's last
	// held change. Zero when neither is known.
	Modified time.Time
}

// MonitoredEntity is one entity and its delivery to each target that
// receives it.
type MonitoredEntity struct {
	Type, ID string
	// Modified is the entity's latest change the stream holds, zero when
	// it holds none.
	Modified time.Time
	seq      int64
	Targets  []TargetStatus
}

// Status is the entity's status across its targets as 7.x counts it,
// worst first: failure when any target failed, in_progress when any is
// pending or in progress, otherwise success.
func (e MonitoredEntity) Status() SyncStatus {
	out := StatusSuccess
	for _, t := range e.Targets {
		switch t.Status {
		case StatusFailure:
			return StatusFailure
		case StatusPending, StatusInProgress:
			out = StatusInProgress
		}
	}
	return out
}

// Window bounds the entities by their latest change; nil ends are open.
type Window struct {
	After, Before *time.Time
}

func (w Window) set() bool { return w.After != nil || w.Before != nil }

// holds reports whether an entity last changed at m falls in the window.
// An entity whose change the stream no longer holds has no known time and
// falls in no window.
func (w Window) holds(m time.Time) bool {
	if !w.set() {
		return true
	}
	return !m.IsZero() && (w.After == nil || m.After(*w.After)) && (w.Before == nil || m.Before(*w.Before))
}

func (w Window) check() error {
	if w.After != nil && w.Before != nil && !w.Before.After(*w.After) {
		return invalid("modified_before must be later than modified_after")
	}
	return nil
}

// EntityQuery is getMonitoringEntityList's filters and page.
type EntityQuery struct {
	Type string
	// Status is success, failure, in_progress or all, in any case; "" is all.
	Status string
	// Sources and Targets are JPD ids; nil is every one.
	Sources, Targets []string
	Search           string
	Window           Window
	// PageSize is 1 or more, capped at MaxPageSize; 0 is DefaultPageSize.
	PageSize  int
	PageToken string
}

// The list's page sizes, from the spec.
const (
	DefaultPageSize = 50
	MaxPageSize     = 100
)

// EntityPage is one page of the list.
type EntityPage struct {
	Entities []MonitoredEntity
	// Next is the token of the next page, "" on the last.
	Next  string
	Total int
}

// TypeCounts is one type's entities by status.
type TypeCounts struct {
	Type                         string
	Failure, InProgress, Success int64
}

// Summary is getMonitoringSummary's answer.
type Summary struct {
	Types []TypeCounts
	At    time.Time
}

// MonitorStore is what monitoring reads: the topologies and peer records
// with the outbox cursors, in one transaction.
type MonitorStore interface {
	Store
	Outbox() outbox.OutboxStore
}

// AccessEntities lists the entities the access stream reports on
// (accessfed.Stream).
type AccessEntities interface {
	Tracked(ctx context.Context, self string) ([]accessfed.Tracked, error)
}

// Monitor serves Grid monitoring (TOPO-05): for each entity this instance
// federates through Access Federation and each site of a topology that
// receives it, the status the site's access stream cursor gives the
// entity's latest change (decision 0025). This instance is the only
// source it reports: the other sites' deliveries are recorded on them.
type Monitor struct {
	// Grid supplies the administrator check, the stored topology and the
	// JPD view of its sites.
	Grid   Service
	Store  MonitorStore
	Access AccessEntities
}

// snapshot is one consistent read: the topology's sites, the source and
// every tracked entity with its targets.
type snapshot struct {
	source   api.GridSite
	sites    map[string]api.GridSite
	entities []MonitoredEntity
}

func (m Monitor) read(ctx context.Context, key string) (snapshot, error) {
	var out snapshot
	if err := m.Grid.authorize(ctx); err != nil {
		return out, err
	}
	if m.Store == nil || m.Access == nil {
		return out, fmt.Errorf("grid monitoring store: %w", kernel.ErrStore)
	}
	err := m.Store.ReadTx(ctx, func(ctx context.Context) error {
		t, err := m.Grid.GridTopology(ctx, key)
		if err != nil {
			return err
		}
		out.sites = map[string]api.GridSite{}
		for _, s := range t.Sites {
			out.sites[s.JPDID] = s
			if s.Local {
				out.source = s
			}
		}
		if out.source.JPDID == "" {
			// A topology always holds this instance; one restored without
			// it federates nothing from here.
			return nil
		}
		targets, err := m.receivers(ctx, t)
		if err != nil {
			return err
		}
		tracked, err := m.Access.Tracked(ctx, out.source.JPDID)
		if err != nil {
			return fmt.Errorf("grid monitoring entities: %w", err)
		}
		out.entities = make([]MonitoredEntity, 0, len(tracked))
		for _, tr := range tracked {
			out.entities = append(out.entities, out.entity(tr, targets))
		}
		return nil
	})
	return out, err //nolint:wrapcheck // the transaction's own errors are wrapped
}

// receiver is one site that is a registered Access Federation target, with
// its cursor on the access stream.
type receiver struct {
	site   api.GridSite
	target model.AccessFederationTarget
	cursor outbox.PeerCursor
	// known is false before the target's cursor exists: nothing was sent
	// or acknowledged, not even its registration's snapshot.
	known bool
}

func (m Monitor) receivers(ctx context.Context, t api.GridTopology) ([]receiver, error) {
	registered, err := m.Store.Platform().AccessTargets(ctx)
	if err != nil {
		return nil, fmt.Errorf("access federation targets: %w", err)
	}
	var out []receiver
	for _, site := range t.Sites {
		if site.Local {
			continue
		}
		i := slices.IndexFunc(registered, func(a model.AccessFederationTarget) bool { return a.PeerInstanceID == site.JPDID })
		if i < 0 {
			continue
		}
		r := receiver{site: site, target: registered[i]}
		r.cursor, err = m.Store.Outbox().Cursor(ctx, site.JPDID, model.AccessStream)
		switch {
		case err == nil:
			r.known = true
		case !errors.Is(err, kernel.ErrNotFound):
			return nil, fmt.Errorf("peer %s cursor on %s: %w", site.JPDID, model.AccessStream, err)
		}
		out = append(out, r)
	}
	return out, nil
}

// entity derives tr's status at each receiver that admits it.
func (s snapshot) entity(tr accessfed.Tracked, targets []receiver) MonitoredEntity {
	typ, id := publicType(tr.Entity, tr.Key)
	e := MonitoredEntity{Type: typ, ID: id, Modified: tr.Modified, seq: tr.Seq, Targets: []TargetStatus{}}
	for _, r := range targets {
		if !accessfed.Admits(r.target, tr.Entity, tr.Key) {
			continue
		}
		ts := TargetStatus{
			Source: s.source.JPDID, SourceName: s.source.Name,
			Target: r.site.JPDID, TargetName: r.site.Name,
			Status: deliveryStatus(tr.Seq, r), Modified: tr.Modified,
		}
		if ts.Status == StatusFailure {
			ts.Description = r.cursor.LastError
		}
		if ts.Status != StatusPending && !r.cursor.LastSent.IsZero() {
			ts.Modified = r.cursor.LastSent
		}
		e.Targets = append(e.Targets, ts)
	}
	return e
}

// deliveryStatus is the status of the entry at seq with r (decision 0025):
// success at or below the acknowledged sequence, failure past it while the
// cursor holds an error, in_progress at or below the sequence sent, and
// pending when it is queued. An entity with no held entry was acknowledged
// and pruned, or reached the target in its snapshot; only a target with no
// cursor yet has not received it.
func deliveryStatus(seq int64, r receiver) SyncStatus {
	if seq == 0 {
		if r.known {
			return StatusSuccess
		}
		return StatusPending
	}
	switch r.cursor.Of(seq) {
	case outbox.DeliveryAcknowledged:
		return StatusSuccess
	case outbox.DeliveryFailed:
		return StatusFailure
	case outbox.DeliverySent:
		return StatusInProgress
	default:
		return StatusPending
	}
}

// publicType is the spec's type and id of an access stream entity: the
// environments type holds the global roles too, under keys of their own.
func publicType(e accessapi.IdentityEntity, key string) (string, string) {
	if e != accessapi.IdentityEnvironments {
		return string(e), key
	}
	role, name, ok := accessapi.ParseEnvironmentsKey(key)
	switch {
	case !ok:
		return TypeEnvironments, key
	case role:
		return TypeRoles, name
	default:
		return TypeEnvironments, name
	}
}

// knownType reports whether t is one of the spec's monitored types.
func knownType(t string) bool {
	return slices.Contains(monitoredTypes, t) || slices.Contains(systemTypes, t)
}

func unsupportedType(t string) error {
	return invalid(fmt.Sprintf("Unsupported entity type '%s'", t))
}

// Entities serves getMonitoringEntityList to an administrator: the
// entities of one type that reach at least one of the selected targets,
// newest change first, filtered and paged.
func (m Monitor) Entities(ctx context.Context, key string, q EntityQuery) (EntityPage, error) {
	snap, err := m.read(ctx, key)
	if err != nil {
		return EntityPage{}, err
	}
	match, err := q.matcher(snap)
	if err != nil {
		return EntityPage{}, err
	}
	offset, err := parsePageToken(q.PageToken)
	if err != nil {
		return EntityPage{}, err
	}
	size := q.PageSize
	switch {
	case size == 0:
		size = DefaultPageSize
	case size < 0:
		return EntityPage{}, invalid("page_size must be between 1 and 100")
	}
	size = min(size, MaxPageSize)
	var all []MonitoredEntity
	for _, e := range snap.entities {
		if e, ok := match(e); ok {
			all = append(all, e)
		}
	}
	slices.SortStableFunc(all, func(a, b MonitoredEntity) int {
		return cmp.Or(cmp.Compare(b.seq, a.seq), strings.Compare(a.ID, b.ID))
	})
	page := EntityPage{Total: len(all), Entities: []MonitoredEntity{}}
	if offset < len(all) {
		end := min(offset+size, len(all))
		page.Entities = all[offset:end]
		if end < len(all) {
			page.Next = pageToken(end)
		}
	}
	return page, nil
}

// matcher validates q against the topology and returns the filter: an
// entity of q's type, narrowed to the selected targets, that still has
// one, in the window, with the id prefix and the status asked for.
func (q EntityQuery) matcher(snap snapshot) (func(MonitoredEntity) (MonitoredEntity, bool), error) {
	if !knownType(q.Type) {
		return nil, unsupportedType(q.Type)
	}
	status := SyncStatus(strings.ToLower(q.Status))
	switch status {
	case "", "all":
		status = ""
	case StatusSuccess, StatusFailure, StatusInProgress:
	default:
		return nil, invalid(fmt.Sprintf("Invalid status '%s'; use failure, success, in_progress or all", q.Status))
	}
	if (q.Window.After == nil) != (q.Window.Before == nil) {
		return nil, invalid("modified_after and modified_before must be given together")
	}
	if err := q.Window.check(); err != nil {
		return nil, err
	}
	fromHere := q.Sources == nil
	for _, id := range q.Sources {
		if _, ok := snap.sites[id]; !ok {
			return nil, invalid(fmt.Sprintf("Source JPD '%s' is not a site of the topology", id))
		}
		fromHere = fromHere || id == snap.source.JPDID
	}
	return func(e MonitoredEntity) (MonitoredEntity, bool) {
		if !fromHere || e.Type != q.Type || !strings.HasPrefix(e.ID, q.Search) || !q.Window.holds(e.Modified) {
			return e, false
		}
		if q.Targets != nil {
			e.Targets = slices.DeleteFunc(slices.Clone(e.Targets), func(t TargetStatus) bool {
				return !slices.Contains(q.Targets, t.Target)
			})
		}
		if len(e.Targets) == 0 || status != "" && e.Status() != status {
			return e, false
		}
		return e, true
	}, nil
}

// pageToken is an opaque token for the page starting at offset. The list
// is derived anew for every page, so an offset into its stable order is
// all a page needs.
func pageToken(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte("o" + strconv.Itoa(offset)))
}

func parsePageToken(token string) (int, error) {
	if token == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err == nil && len(raw) > 1 && raw[0] == 'o' {
		if n, err := strconv.Atoi(string(raw[1:])); err == nil && n >= 0 {
			return n, nil
		}
	}
	return 0, invalid("Invalid page_token")
}

// Summary serves getMonitoringSummary to an administrator: per type, the
// entities in the window by their status across every target, so each
// count is the total the list answers for that status.
func (m Monitor) Summary(ctx context.Context, key string, w Window, system bool) (Summary, error) {
	snap, err := m.read(ctx, key)
	if err != nil {
		return Summary{}, err
	}
	if err := w.check(); err != nil {
		return Summary{}, err
	}
	types := slices.Clone(monitoredTypes)
	if system {
		types = append(types, systemTypes...)
	}
	counts := make(map[string]*TypeCounts, len(types))
	out := Summary{At: m.Grid.now().UTC(), Types: make([]TypeCounts, len(types))}
	for i, t := range types {
		out.Types[i].Type = t
		counts[t] = &out.Types[i]
	}
	for _, e := range snap.entities {
		c, ok := counts[e.Type]
		if !ok || len(e.Targets) == 0 || !w.holds(e.Modified) {
			continue
		}
		switch e.Status() {
		case StatusFailure:
			c.Failure++
		case StatusInProgress:
			c.InProgress++
		default:
			c.Success++
		}
	}
	return out, nil
}

// Entity serves getMonitoringEntityDetail to an administrator: one entity
// and its status at every target that receives it; kernel.ErrNotFound when
// the access stream reports no entity of that type and id.
func (m Monitor) Entity(ctx context.Context, key, typ, id string) (MonitoredEntity, error) {
	snap, err := m.read(ctx, key)
	if err != nil {
		return MonitoredEntity{}, err
	}
	if !knownType(typ) {
		return MonitoredEntity{}, unsupportedType(typ)
	}
	for _, e := range snap.entities {
		if e.Type == typ && e.ID == id {
			return e, nil
		}
	}
	return MonitoredEntity{}, &Error{Kind: kernel.ErrNotFound, Message: fmt.Sprintf("Entity '%s' of type '%s' not found", id, typ)}
}
