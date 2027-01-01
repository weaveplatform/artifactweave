package source

import (
	"context"
	"slices"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ProjectRead is the authority of one read a project-scoped remote makes of
// the repository another project shares with its project (#487). The
// application's Project hook builds it for each request, after the
// caller's Read on the consumer remote, from the current proxied share; it
// is never persisted and never taken from HTTP input.
//
// The read goes to the shared repository's own route on this server, in
// process, as Subject: no token is minted and no administrator credential
// is used (owner decision 1). Its decider (ProjectDecider) allows on the
// shared repository only what Access allows on the consumer at the same
// path, within the share's ceiling, the most restrictive of the three
// (share-repositories-across-multiple-projects.md).
type ProjectRead struct {
	// Consumer is the project-scoped remote's configuration snapshot.
	Consumer repo.Config
	// Producer is the shared repository's key and class.
	Producer accessapi.Repo
	// Mode is the share's mode, READ_ONLY_PROXIED or READ_WRITE_PROXIED, and
	// Revision the share's revision the read was admitted under.
	Mode     string
	Revision string
	// Network reports whether the shared repository, a remote, may fetch
	// from its own upstream: only for a READ_WRITE_PROXIED share and a
	// caller with Write on the consumer. Otherwise only what the shared
	// repository stores or has cached is read, and an uncached file is not
	// found (share-repositories-across-multiple-projects.md).
	Network bool
	// Chain is the project-scoped remotes this read has passed through,
	// outermost first, the consumer last; a read that would enter one again,
	// or pass more than MaxProjectChain, is refused.
	Chain   []string
	Subject kernel.Principal
	Access  accessapi.Decider
}

// MaxProjectChain bounds the project-scoped remotes one read passes
// through. Configuration refuses cycles and chains this long
// (repos.MaxProjectSourceDepth, which it must equal); this catches a graph
// formed around that check [I].
const MaxProjectChain = 8

type (
	projectReadKey  struct{}
	incomingReadKey struct{}
)

// WithProjectRead returns ctx carrying r, the read a project-scoped remote
// makes, for its in-process transport (Service.Read sets it around the
// backend read).
func WithProjectRead(ctx context.Context, r ProjectRead) context.Context {
	return context.WithValue(ctx, projectReadKey{}, r)
}

// ProjectReadFrom returns the ProjectRead WithProjectRead put in ctx.
func ProjectReadFrom(ctx context.Context) (ProjectRead, bool) {
	r, ok := ctx.Value(projectReadKey{}).(ProjectRead)
	return r, ok
}

// WithIncomingRead returns ctx, the context of the in-process request r
// makes of r.Producer, marked as admitted by r: the shared repository's own
// read then narrows its caller's rights (ProjectDecider), network
// (projectNetwork) and chain (NextChain) by it. Only the transport sets it,
// on a context of its own.
func WithIncomingRead(ctx context.Context, r ProjectRead) context.Context {
	return context.WithValue(ctx, incomingReadKey{}, r)
}

// IncomingRead returns the ProjectRead that admitted the request of ctx.
func IncomingRead(ctx context.Context) (ProjectRead, bool) {
	r, ok := ctx.Value(incomingReadKey{}).(ProjectRead)
	return r, ok
}

// FlightPartition separates the shared fills of a project-scoped remote by
// caller and network capability: the fill runs as its first caller, so a
// caller who may not reach the shared repository's upstream must never
// wait on, and take, another's fill that did. Empty outside such a read.
func FlightPartition(ctx context.Context) string {
	r, ok := ProjectReadFrom(ctx)
	if !ok {
		return ""
	}
	network := "cache"
	if r.Network {
		network = "network"
	}
	return strings.Join([]string{"project", r.Consumer.Key, r.Subject.Name, r.Mode, r.Revision, network}, "\x00")
}

// projectNetwork narrows a read's permit for a repository that a
// project-scoped remote reads in process: without network capability it
// serves only what the repository stores or has cached.
func projectNetwork(ctx context.Context, q Request, p *Permit) {
	r, ok := IncomingRead(ctx)
	if ok && strings.EqualFold(r.Producer.Key, q.Repo.Key) && !r.Network {
		p.UpstreamNetworkAllowed = false
	}
}

// ProjectDecider is the decider of the in-process read r: on r.Producer and
// its cache it allows what outer, the caller's current decider, allows on
// r.Consumer at the same path, within the share's ceiling, Read and, for a
// read that may reach the network, Write, which a remote asks before it
// keeps what it fetches. It allows nothing else: no other repository, no
// administration and no system capability.
func ProjectDecider(outer accessapi.Decider, r ProjectRead) accessapi.Decider {
	ceiling := accessapi.ActionRead
	if r.Network {
		ceiling |= accessapi.ActionWrite
	}
	return projectDecider{outer: outer, read: r, ceiling: ceiling}
}

type projectDecider struct {
	outer   accessapi.Decider
	read    ProjectRead
	ceiling accessapi.Actions
}

func (d projectDecider) consumer() accessapi.Repo {
	return port.Target(d.read.Consumer)
}

func (d projectDecider) producer(r accessapi.Repo) bool {
	key, _ := repo.ResolveKey(r.Key)
	return strings.EqualFold(key, d.read.Producer.Key)
}

func (d projectDecider) admits(rt accessapi.ResourceType, r accessapi.Repo, want accessapi.Actions) bool {
	if r.Withheld && want&accessapi.ActionRead != 0 {
		// The shared repository is itself a project-scoped remote whose own
		// share is gone; outer is asked about the consumer and cannot know.
		return false
	}
	return d.outer != nil && rt == accessapi.ResourceArtifact && want != 0 && want&^d.ceiling == 0 && d.producer(r)
}

func (d projectDecider) IsAdmin() bool { return false }

func (d projectDecider) Groups() []string {
	if d.outer == nil {
		return nil
	}
	return d.outer.Groups()
}

func (d projectDecider) IsRepoVisible(r accessapi.Repo) bool { return d.producer(r) }

func (d projectDecider) VisibleRepos() accessapi.RepoVisibility {
	return accessapi.RepoVisibility{{Keys: []string{d.read.Producer.Key}}}
}

func (d projectDecider) Allows(rt accessapi.ResourceType, r accessapi.Repo, path string, want accessapi.Actions) bool {
	return d.admits(rt, r, want) && d.outer.Allows(rt, d.consumer(), path, want)
}

func (d projectDecider) AllowsFolder(rt accessapi.ResourceType, r accessapi.Repo, path string, want accessapi.Actions) bool {
	return d.admits(rt, r, want) && d.outer.AllowsFolder(rt, d.consumer(), path, want)
}

func (d projectDecider) AllowsAll(rt accessapi.ResourceType, r accessapi.Repo, folder string, want accessapi.Actions) bool {
	return d.admits(rt, r, want) && d.outer.AllowsAll(rt, d.consumer(), folder, want)
}

func (projectDecider) System(string, kernel.ScopeActions) bool { return false }

func (projectDecider) ManagesRepository(string, string, accessapi.RepositoryOperation) bool {
	return false
}

func (projectDecider) ManagesProject(string, accessapi.ProjectOperation) bool { return false }

func (projectDecider) HasProjectAdministration() bool { return false }

func (projectDecider) ManagesWebhook(string, string, string, kernel.ScopeActions) bool { return false }

func (projectDecider) HasWebhookAccess(string, kernel.ScopeActions) bool { return false }

// NextChain is the incoming read's chain with the consumer of a nested read appended, and
// false when that consumer is already on it or the chain would pass
// MaxProjectChain: the read would return to a remote it came through.
func NextChain(ctx context.Context, consumer string) ([]string, bool) {
	var chain []string
	if r, ok := IncomingRead(ctx); ok {
		chain = r.Chain
	}
	if slices.ContainsFunc(chain, func(k string) bool { return strings.EqualFold(k, consumer) }) ||
		len(chain) >= MaxProjectChain {
		return nil, false
	}
	return append(slices.Clone(chain), consumer), true
}
