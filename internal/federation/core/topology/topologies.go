package topology

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Grid topology limits from the 7.x createGridTopology reference: a name of
// at most 256 ASCII characters with a letter, a key of 2 to 32 characters,
// and at least two sites.
const (
	maxNameLen = 256
	maxKeyLen  = 32
	minKeyLen  = 2
	minSites   = 2
)

// Error is a refusal of a topology operation whose Message the Grid API
// shows as it is. Kind is kernel.ErrInvalid (400, with Details naming the
// failing sites), kernel.ErrNotFound (404) or kernel.ErrConflict (409).
type Error struct {
	Kind    error
	Message string
	Details []Detail
}

func (e *Error) Error() string { return e.Message }

// Unwrap lets errors.Is match the refusal's kind.
func (e *Error) Unwrap() error { return e.Kind }

// Detail is why one site failed validation, as the check ran from Source
// (this instance) to Target (the site named in the request).
type Detail struct {
	SourceSite, SourceSiteName string
	TargetSite, TargetSiteName string
	// Status is a short code: unknown, duplicate, missing, or the JPD
	// status that kept the site out.
	Status      string
	Description string
}

// Site validation statuses that are not JPD statuses.
const (
	detailUnknown   = "unknown"
	detailDuplicate = "duplicate"
	detailMissing   = "missing"
	detailNoURL     = "no_base_url"
)

func invalid(message string, details ...Detail) *Error {
	return &Error{Kind: kernel.ErrInvalid, Message: message, Details: details}
}

func notFound(key string) *Error {
	return &Error{Kind: kernel.ErrNotFound, Message: fmt.Sprintf("Topology '%s' not found", key)}
}

// TopologyInput is a createGridTopology request: Sites are JPD names as
// GET /grid/api/v1/jpds lists them.
type TopologyInput struct {
	Name        string
	Description string
	Sites       []string
}

// TopologyPatch is an updateGridTopology request; nil fields keep their
// values, and Sites replaces the whole list.
type TopologyPatch struct {
	Name        *string
	Description *string
	Sites       *[]string
}

// TopologyList is listGridTopologies' answer.
type TopologyList struct {
	Topologies []api.GridTopology
	// Eligible counts the JPDs that may join a topology: every JPD, since
	// artifactweave instances carry no licence tiers.
	Eligible int
}

// Key derives a topology key from its name as the 7.x reference describes
// it: lowercased, spaces and underscores as hyphens, every other character
// outside a-z, 0-9 and the hyphen dropped, starting at the first letter and
// truncated to 32 characters. Trailing hyphens are dropped too, since the
// reference's key pattern ends in a letter or digit [I]. A key shorter than
// two characters is "", which the caller refuses.
func Key(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r == ' ' || r == '_':
			b.WriteByte('-')
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		}
	}
	key := b.String()
	if i := strings.IndexFunc(key, func(r rune) bool { return r >= 'a' && r <= 'z' }); i >= 0 {
		key = key[i:]
	} else {
		key = ""
	}
	if len(key) > maxKeyLen {
		key = key[:maxKeyLen]
	}
	key = strings.TrimRight(key, "-")
	if len(key) < minKeyLen {
		return ""
	}
	return key
}

// checkName applies the reference's name limits.
func checkName(name string) error {
	switch {
	case name == "":
		return invalid("Topology name is required")
	case len(name) > maxNameLen:
		return invalid(fmt.Sprintf("Topology name must be at most %d characters", maxNameLen))
	case strings.IndexFunc(name, func(r rune) bool { return r > unicode.MaxASCII }) >= 0:
		return invalid("Topology name must be ASCII")
	case !strings.ContainsFunc(name, func(r rune) bool { return r < unicode.MaxASCII && unicode.IsLetter(r) }):
		return invalid("Topology name must contain a letter")
	}
	return nil
}

// sites is the JPD view a validation and a derivation read once: every JPD
// by ID and by name.
type sites struct {
	local  api.JPD
	byID   map[string]api.JPD
	byName map[string][]api.JPD
	count  int
}

func (s Service) sites(ctx context.Context) (sites, error) {
	jpds, err := s.JPDs(ctx)
	if err != nil {
		return sites{}, err
	}
	out := sites{byID: map[string]api.JPD{}, byName: map[string][]api.JPD{}, count: len(jpds)}
	for _, j := range jpds {
		out.byID[j.ID] = j
		out.byName[j.Name] = append(out.byName[j.Name], j)
		if j.Local {
			out.local = j
		}
	}
	return out, nil
}

// resolve finds the JPD a request names: by name as the JPD list shows it,
// or by ID, which every JPD can also be named by. A name two JPDs share is
// refused rather than guessed.
func (v sites) resolve(name string) (api.JPD, string) {
	switch matches := v.byName[name]; len(matches) {
	case 1:
		return matches[0], ""
	case 0:
		if j, ok := v.byID[name]; ok {
			return j, ""
		}
		return api.JPD{}, detailUnknown
	default:
		return api.JPD{}, detailDuplicate
	}
}

func (v sites) detail(target, targetName, status, description string) Detail {
	return Detail{
		SourceSite: v.local.ID, SourceSiteName: v.local.Name,
		TargetSite: target, TargetSiteName: targetName,
		Status: status, Description: description,
	}
}

// validateSites resolves a site list and applies the reference's rules: at
// least two sites, each named once, each a JPD this instance knows that is
// ONLINE with a base URL, and this instance among them. Every failing site
// is a detail of one refusal, so a caller fixes them all at once.
func (v sites) validateSites(names []string) ([]model.TopologySite, error) {
	if len(names) < minSites {
		return nil, invalid(fmt.Sprintf("A topology needs at least %d sites", minSites))
	}
	var (
		details []Detail
		out     []model.TopologySite
		seen    = map[string]bool{}
		local   bool
	)
	for _, name := range names {
		j, problem := v.resolve(name)
		switch {
		case problem == detailUnknown:
			details = append(details, v.detail(name, "", detailUnknown,
				"No JPD named '"+name+"' is known to this instance"))
			continue
		case problem == detailDuplicate:
			details = append(details, v.detail(name, "", detailDuplicate,
				"More than one JPD is named '"+name+"'; name the site by its JPD id"))
			continue
		case seen[j.ID]:
			details = append(details, v.detail(name, j.Name, detailDuplicate,
				"The site '"+name+"' is listed more than once"))
			continue
		case j.Status != api.JPDOnline:
			details = append(details, v.detail(name, j.Name, string(j.Status), j.StatusMessage))
		case j.URL == "":
			details = append(details, v.detail(name, j.Name, detailNoURL,
				"The JPD '"+name+"' has no base URL"))
		}
		seen[j.ID] = true
		local = local || j.Local
		out = append(out, model.TopologySite{SiteName: name, PeerInstanceID: j.ID})
	}
	if !local {
		details = append(details, v.detail(v.local.Name, v.local.Name, detailMissing,
			"The local JPD must be one of the sites"))
	}
	if len(details) > 0 {
		return nil, invalid("Topology validation failed", details...)
	}
	return out, nil
}

// site derives one stored site's state. A pending removal outranks the
// JPD's status; a site whose peer was unpaired since reads Disconnected.
func (v sites) site(stored model.TopologySite) api.GridSite {
	out := api.GridSite{Name: stored.SiteName, JPDID: stored.PeerInstanceID}
	j, known := v.byID[stored.PeerInstanceID]
	if known {
		out.Local, out.Location = j.Local, j.Location
	}
	switch {
	case stored.PendingRemoval:
		out.Status = api.SitePendingRemoval
		out.StatusDescription = "The site was removed while it was not reachable; " +
			"the next update of the topology completes the removal once it is"
	case !known:
		out.Status = api.SiteDisconnected
		out.StatusDescription = "The JPD is no longer paired with this instance"
	default:
		out.Status = api.SiteStatusOf(j.Status)
		out.StatusDescription = j.StatusMessage
	}
	return out
}

func (v sites) topology(t model.Topology) api.GridTopology {
	out := api.GridTopology{
		Key: t.Key, Name: t.Name, Description: t.Description,
		Created: t.Created, Modified: t.Modified,
		Sites: make([]api.GridSite, 0, len(t.Sites)),
	}
	for _, s := range t.Sites {
		out.Sites = append(out.Sites, v.site(s))
	}
	slices.SortFunc(out.Sites, func(a, b api.GridSite) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// GridTopologies returns every topology ordered by key with each site's
// status derived now.
func (s Service) GridTopologies(ctx context.Context) ([]api.GridTopology, error) {
	v, err := s.sites(ctx)
	if err != nil {
		return nil, err
	}
	stored, err := s.Store.Platform().Topologies(ctx)
	if err != nil {
		return nil, fmt.Errorf("list topologies: %w", err)
	}
	out := make([]api.GridTopology, 0, len(stored))
	for _, t := range stored {
		out = append(out, v.topology(t))
	}
	return out, nil
}

// GridTopology returns one topology with each site's status derived now;
// kernel.ErrNotFound when no topology has key.
func (s Service) GridTopology(ctx context.Context, key string) (api.GridTopology, error) {
	t, err := s.stored(ctx, key)
	if err != nil {
		return api.GridTopology{}, err
	}
	v, err := s.sites(ctx)
	if err != nil {
		return api.GridTopology{}, err
	}
	return v.topology(t), nil
}

func (s Service) stored(ctx context.Context, key string) (model.Topology, error) {
	t, err := s.Store.Platform().Topology(ctx, key)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.Topology{}, notFound(key)
	}
	if err != nil {
		return model.Topology{}, fmt.Errorf("read topology %s: %w", key, err)
	}
	return t, nil
}

func (s Service) authorize(ctx context.Context) error {
	if s.Authorize == nil {
		return fmt.Errorf("topology authority unavailable: %w", kernel.ErrStore)
	}
	return s.Authorize(ctx)
}

// ListTopologies serves listGridTopologies to an administrator.
func (s Service) ListTopologies(ctx context.Context) (TopologyList, error) {
	if err := s.authorize(ctx); err != nil {
		return TopologyList{}, err
	}
	all, err := s.GridTopologies(ctx)
	if err != nil {
		return TopologyList{}, err
	}
	jpds, err := s.JPDs(ctx)
	if err != nil {
		return TopologyList{}, err
	}
	return TopologyList{Topologies: all, Eligible: len(jpds)}, nil
}

// GetTopology serves getGridTopology to an administrator.
func (s Service) GetTopology(ctx context.Context, key string) (api.GridTopology, error) {
	if err := s.authorize(ctx); err != nil {
		return api.GridTopology{}, err
	}
	return s.GridTopology(ctx, key)
}

// CreateTopology serves createGridTopology to an administrator: it
// validates in, then stores the topology unless one with its key, or any
// other, exists. The reference allows one topology per Grid, and in
// artifactweave this instance is its own Grid.
func (s Service) CreateTopology(ctx context.Context, in TopologyInput) (api.GridTopology, error) {
	if err := s.authorize(ctx); err != nil {
		return api.GridTopology{}, err
	}
	if err := checkName(in.Name); err != nil {
		return api.GridTopology{}, err
	}
	key := Key(in.Name)
	if key == "" {
		return api.GridTopology{}, invalid(fmt.Sprintf(
			"The topology key derived from the name must be %d to %d letters, digits or hyphens, starting with a letter",
			minKeyLen, maxKeyLen))
	}
	v, err := s.sites(ctx)
	if err != nil {
		return api.GridTopology{}, err
	}
	sites, err := v.validateSites(in.Sites)
	if err != nil {
		return api.GridTopology{}, err
	}
	now := s.now().UTC()
	t := model.Topology{
		Key: key, Name: in.Name, Description: in.Description, Sites: sites,
		Created: now, Modified: now,
	}
	err = s.Store.Tx(ctx, func(ctx context.Context) error {
		all, err := s.Store.Platform().Topologies(ctx)
		if err != nil {
			return fmt.Errorf("list topologies: %w", err)
		}
		for _, other := range all {
			if other.Key == key {
				return &Error{Kind: kernel.ErrConflict, Message: fmt.Sprintf("Topology '%s' already exists", key)}
			}
		}
		if len(all) > 0 {
			return &Error{Kind: kernel.ErrConflict, Message: fmt.Sprintf(
				"Only one topology is supported; delete topology '%s' first", all[0].Key)}
		}
		if err := s.Store.Platform().PutTopology(ctx, t); err != nil {
			return fmt.Errorf("store topology %s: %w", key, err)
		}
		return nil
	})
	if err != nil {
		return api.GridTopology{}, err //nolint:wrapcheck // the transaction's own errors are wrapped
	}
	return v.topology(t), nil
}

// UpdateTopology serves updateGridTopology to an administrator. A new site
// list replaces the old one: a site it drops is removed at once when its
// JPD is reachable, refused while the JPD is Disconnected unless force is
// set, and then kept as a pending removal. Every update, even one that
// changes only the name, retries the pending removals, and then runs
// Follow so linked repositories take the stored sites as members.
func (s Service) UpdateTopology(ctx context.Context, key string, p TopologyPatch, force bool) (api.GridTopology, error) {
	if err := s.authorize(ctx); err != nil {
		return api.GridTopology{}, err
	}
	if p.Name != nil {
		if err := checkName(*p.Name); err != nil {
			return api.GridTopology{}, err
		}
	}
	v, err := s.sites(ctx)
	if err != nil {
		return api.GridTopology{}, err
	}
	var out model.Topology
	err = s.Store.Tx(ctx, func(ctx context.Context) error {
		t, err := s.stored(ctx, key)
		if err != nil {
			return err
		}
		if p.Name != nil {
			t.Name = *p.Name
		}
		if p.Description != nil {
			t.Description = *p.Description
		}
		if t.Sites, err = v.update(t.Sites, p.Sites, force); err != nil {
			return err
		}
		t.Modified = s.now().UTC()
		if err := s.Store.Platform().PutTopology(ctx, t); err != nil {
			return fmt.Errorf("store topology %s: %w", key, err)
		}
		if s.Follow != nil {
			// Every update, a name-only one too, may complete pending
			// removals, so the members follow whatever was stored.
			if err := s.Follow(ctx, key); err != nil {
				return err
			}
		}
		out = t
		return nil
	})
	if err != nil {
		return api.GridTopology{}, err //nolint:wrapcheck // the transaction's own errors are wrapped
	}
	return v.topology(out), nil
}

// reachable reports whether a removal of the site backed by id can be
// applied now: its JPD answers (Connected or Partially Connected), or it
// is no longer paired, which leaves nothing to remove from it.
func (v sites) reachable(id string) bool {
	j, known := v.byID[id]
	return !known || api.SiteStatusOf(j.Status) != api.SiteDisconnected
}

// update applies a patch's site list to stored: nil keeps the list and
// retries its pending removals.
func (v sites) update(stored []model.TopologySite, names *[]string, force bool) ([]model.TopologySite, error) {
	if names == nil {
		out := make([]model.TopologySite, 0, len(stored))
		for _, site := range stored {
			if !site.PendingRemoval || !v.reachable(site.PeerInstanceID) {
				out = append(out, site)
			}
		}
		return out, nil
	}
	next, err := v.validateSites(*names)
	if err != nil {
		return nil, err
	}
	kept := map[string]bool{}
	for _, site := range next {
		kept[site.PeerInstanceID] = true
	}
	var refused []Detail
	for _, site := range stored {
		if kept[site.PeerInstanceID] || v.reachable(site.PeerInstanceID) {
			continue
		}
		if !force && !site.PendingRemoval {
			j := v.byID[site.PeerInstanceID]
			refused = append(refused, v.detail(site.SiteName, j.Name, string(api.SiteDisconnected),
				"The site's JPD is disconnected; remove it with force=true"))
			continue
		}
		site.PendingRemoval = true
		next = append(next, site)
	}
	if len(refused) > 0 {
		return nil, invalid("Topology validation failed", refused...)
	}
	return next, nil
}

// DeleteTopology serves deleteGridTopology to an administrator. A topology
// a repository still links (gridTopologyId) is kept with a 409: the
// repository would otherwise name a topology that no longer exists.
func (s Service) DeleteTopology(ctx context.Context, key string) error {
	if err := s.authorize(ctx); err != nil {
		return err
	}
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the transaction's own errors are wrapped
		if _, err := s.stored(ctx, key); err != nil {
			return err
		}
		if s.Linked != nil {
			repos, err := s.Linked(ctx, key)
			if err != nil {
				return fmt.Errorf("repositories linking topology %s: %w", key, err)
			}
			if len(repos) > 0 {
				return &Error{Kind: kernel.ErrConflict, Message: fmt.Sprintf(
					"Topology '%s' is linked by repositories %s; unlink them first",
					key, strings.Join(repos, ", "))}
			}
		}
		if err := s.Store.Platform().DeleteTopology(ctx, key); err != nil {
			return fmt.Errorf("delete topology %s: %w", key, err)
		}
		return nil
	})
}
