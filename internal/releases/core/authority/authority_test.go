package authority_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

const everything = accessapi.ActionRead | accessapi.ActionAnnotate | accessapi.ActionWrite |
	accessapi.ActionDelete | accessapi.ActionManage | accessapi.ActionScan | accessapi.ActionExecute

var (
	version = model.VersionKey{Repository: "alpha-release-bundles-v2", Name: "app", Version: "1.0"}
	// needs is the table of decision 0046: the actions each operation wants
	// in the release bundle section.
	needs = map[authority.Operation][]accessapi.Actions{
		authority.Read:       {accessapi.ActionRead},
		authority.Annotate:   {accessapi.ActionRead, accessapi.ActionAnnotate},
		authority.Create:     {accessapi.ActionRead, accessapi.ActionWrite},
		authority.Promote:    {accessapi.ActionRead, accessapi.ActionExecute},
		authority.Distribute: {accessapi.ActionRead, accessapi.ActionExecute},
		authority.Delete:     {accessapi.ActionRead, accessapi.ActionDelete},
	}
)

// grant is where a decider of these tests holds its actions.
type grant struct {
	section    accessapi.ResourceType
	repository accessapi.Repo
	path       string
}

// onVersion is the question the authority asks for version: the release
// bundle section, the storing repository as a local one, and the manifest's
// path.
var onVersion = grant{
	accessapi.ResourceReleaseBundle,
	accessapi.Repo{Key: "alpha-release-bundles-v2", Class: "local"},
	"app/1.0/release-bundle.json.evd",
}

// holding is a decider that holds held at g, and nothing anywhere else.
func holding(g grant, held accessapi.Actions) *accessapitest.Decider {
	return &accessapitest.Decider{
		AllowsFunc: func(rt accessapi.ResourceType, repo accessapi.Repo, path string, want accessapi.Actions) bool {
			return (grant{rt, repo, path}) == g && want&^held == 0
		},
	}
}

func as(d accessapi.Decider) context.Context {
	return accessapi.WithCaller(context.Background(), kernel.Principal{Name: "alice"}, d)
}

// current is an authority whose AllowCurrent evaluates to d, whatever the
// request's decider says.
func current(d accessapi.Decider) authority.Authority {
	return authority.Authority{
		Authenticator: &accessapitest.Authenticator{},
		Authorizer: &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
			return d, nil
		}},
		Projects: &accessapitest.Projects{},
	}
}

// TestUnitAuthorityOperations: each operation is allowed with exactly its
// actions on the storing repository's manifest path in the release bundle
// section, and refused without any one of them, or with every action
// somewhere else: on v1's repository, on another storing repository, in
// another section, on another version, or on a repository of another
// class. An administrator is allowed. Allow reads the request's decider and
// AllowCurrent the evaluation in the transaction.
func TestUnitAuthorityOperations(t *testing.T) {
	checks := map[string]func(d accessapi.Decider, op authority.Operation) error{
		"Allow": func(d accessapi.Decider, op authority.Operation) error {
			return authority.Authority{}.Allow(as(d), version, op)
		},
		// The request's decider answers the opposite of d, so the answer
		// can only be the current evaluation's.
		"AllowCurrent": func(d accessapi.Decider, op authority.Operation) error {
			stale := &accessapitest.Decider{Admin: authority.Authority{}.Allow(as(d), version, op) != nil}
			return current(d).AllowCurrent(as(stale), version, op)
		},
	}
	elsewhere := map[string]grant{
		"v1's repository":            {onVersion.section, accessapi.Repo{Key: "release-bundles", Class: "local"}, onVersion.path},
		"the global storing":         {onVersion.section, accessapi.Repo{Key: model.DefaultRepository, Class: "local"}, onVersion.path},
		"the artifact section":       {accessapi.ResourceArtifact, onVersion.repository, onVersion.path},
		"the build section":          {accessapi.ResourceBuild, onVersion.repository, onVersion.path},
		"another version":            {onVersion.section, onVersion.repository, "app/2.0/release-bundle.json.evd"},
		"the version's folder":       {onVersion.section, onVersion.repository, "app/1.0"},
		"a federated class":          {onVersion.section, accessapi.Repo{Key: onVersion.repository.Key, Class: "federated"}, onVersion.path},
		"a repository of no class":   {onVersion.section, accessapi.Repo{Key: onVersion.repository.Key}, onVersion.path},
		"the version's stored files": {onVersion.section, onVersion.repository, "app/1.0/artifacts/generic/a.bin"},
	}
	if len(needs) != 6 {
		t.Fatalf("%d operations in the table, want 6", len(needs))
	}
	for name, check := range checks {
		for op, actions := range needs {
			var all accessapi.Actions
			for _, a := range actions {
				all |= a
			}
			if err := check(holding(onVersion, all), op); err != nil {
				t.Errorf("%s: operation %d with exactly its actions = %v", name, op, err)
			}
			for _, missing := range actions {
				if err := check(holding(onVersion, everything&^missing), op); !errors.Is(err, kernel.ErrForbidden) {
					t.Errorf("%s: operation %d without action %d = %v, want forbidden", name, op, missing, err)
				}
			}
			for where, g := range elsewhere {
				if err := check(holding(g, everything), op); !errors.Is(err, kernel.ErrForbidden) {
					t.Errorf("%s: operation %d with every action on %s = %v, want forbidden", name, op, where, err)
				}
			}
			if err := check(&accessapitest.Decider{}, op); !errors.Is(err, kernel.ErrForbidden) {
				t.Errorf("%s: operation %d with no permission = %v, want forbidden", name, op, err)
			}
			if err := check(&accessapitest.Decider{Admin: true}, op); err != nil {
				t.Errorf("%s: operation %d as an administrator = %v", name, op, err)
			}
		}
		// No operation, and one that does not exist, ask for no action.
		for _, op := range []authority.Operation{0, -1, authority.Delete + 1} {
			for who, d := range map[string]accessapi.Decider{
				"every action":     holding(onVersion, everything),
				"an administrator": &accessapitest.Decider{Admin: true},
			} {
				if err := check(d, op); !errors.Is(err, kernel.ErrForbidden) {
					t.Errorf("%s: operation %d with %s = %v, want forbidden", name, op, who, err)
				}
			}
		}
	}

	// Without a decider, and with a principal no decider was bound to,
	// nothing is allowed.
	admin := &accessapitest.Decider{Admin: true}
	for name, ctx := range map[string]context.Context{
		"no caller":           context.Background(),
		"an unbound decider":  kernel.WithPrincipal(as(admin), kernel.Principal{Name: "bob"}),
		"a principal without": kernel.WithPrincipal(context.Background(), kernel.Principal{Name: "bob"}),
	} {
		a := authority.Authority{}
		if err := a.Allow(ctx, version, authority.Read); !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("Allow with %s = %v, want forbidden", name, err)
		}
		if err := a.AllowName(ctx, version.Repository, version.Name, authority.Read); !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("AllowName with %s = %v, want forbidden", name, err)
		}
		if got := a.Of(ctx, version); got != (model.Permissions{}) {
			t.Errorf("Of with %s = %+v, want nothing", name, got)
		}
	}
}

// TestUnitAuthorityOf: Of reports each permission of the request's caller
// on its own, from the operation's actions.
func TestUnitAuthorityOf(t *testing.T) {
	const read = accessapi.ActionRead
	for _, c := range []struct {
		name string
		d    accessapi.Decider
		want model.Permissions
	}{
		{"nothing", holding(onVersion, 0), model.Permissions{}},
		{"read alone", holding(onVersion, read), model.Permissions{}},
		{"an action without read", holding(onVersion, everything&^read), model.Permissions{}},
		{"annotate", holding(onVersion, read|accessapi.ActionAnnotate), model.Permissions{Annotate: true}},
		// The permission to create does not promote: promote is true
		// exactly when distribute is (decision 79, as replaced).
		{"write", holding(onVersion, read|accessapi.ActionWrite), model.Permissions{Create: true}},
		{"execute", holding(onVersion, read|accessapi.ActionExecute), model.Permissions{Promote: true, Distribute: true}},
		{"delete", holding(onVersion, read|accessapi.ActionDelete), model.Permissions{Delete: true}},
		{"manage and scan", holding(onVersion, read|accessapi.ActionManage|accessapi.ActionScan), model.Permissions{}},
		{"an administrator", &accessapitest.Decider{Admin: true}, model.Permissions{
			Create: true, Promote: true, Distribute: true, Delete: true, Annotate: true,
		}},
		{"every action on v1's repository", holding(grant{
			onVersion.section, accessapi.Repo{Key: "release-bundles", Class: "local"}, onVersion.path,
		}, everything), model.Permissions{}},
	} {
		if got := (authority.Authority{}).Of(as(c.d), version); got != c.want {
			t.Errorf("Of with %s = %+v, want %+v", c.name, got, c.want)
		}
	}
}

// TestUnitAuthorityName: AllowName asks about the name's folder in the
// storing repository, with the operation's actions, and nothing else.
func TestUnitAuthorityName(t *testing.T) {
	folder := grant{onVersion.section, onVersion.repository, "app"}
	// below holds held on the folder g, as the evaluator does for a caller
	// permitted on a path below it.
	below := func(g grant, held accessapi.Actions) *accessapitest.Decider {
		return &accessapitest.Decider{
			AllowsFolderFunc: func(rt accessapi.ResourceType, repo accessapi.Repo, path string, want accessapi.Actions) bool {
				return (grant{rt, repo, path}) == g && want&^held == 0
			},
		}
	}
	name := func(d accessapi.Decider, op authority.Operation) error {
		return authority.Authority{}.AllowName(as(d), version.Repository, version.Name, op)
	}
	for op, actions := range needs {
		var all accessapi.Actions
		for _, a := range actions {
			all |= a
		}
		if err := name(below(folder, all), op); err != nil {
			t.Errorf("operation %d with exactly its actions on the name = %v", op, err)
		}
		for _, missing := range actions {
			if err := name(below(folder, everything&^missing), op); !errors.Is(err, kernel.ErrForbidden) {
				t.Errorf("operation %d without action %d on the name = %v, want forbidden", op, missing, err)
			}
		}
		for where, g := range map[string]grant{
			"another name":          {folder.section, folder.repository, "base"},
			"v1's repository":       {folder.section, accessapi.Repo{Key: "release-bundles", Class: "local"}, folder.path},
			"the artifact section":  {accessapi.ResourceArtifact, folder.repository, folder.path},
			"a federated class":     {folder.section, accessapi.Repo{Key: folder.repository.Key, Class: "federated"}, folder.path},
			"the version's folder":  {folder.section, folder.repository, "app/1.0"},
			"the name with a slash": {folder.section, folder.repository, "app/"},
		} {
			if err := name(below(g, everything), op); !errors.Is(err, kernel.ErrForbidden) {
				t.Errorf("operation %d with every action on %s = %v, want forbidden", op, where, err)
			}
		}
		// A file's permission is not a folder's: the fake's Allows is not
		// asked.
		if err := name(holding(onVersion, everything), op); !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("operation %d judged by Allows = %v, want forbidden", op, err)
		}
		if err := name(&accessapitest.Decider{Admin: true}, op); err != nil {
			t.Errorf("operation %d on a name as an administrator = %v", op, err)
		}
	}
	if err := name(below(folder, everything), 0); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("no operation on a name = %v, want forbidden", err)
	}
}

// TestUnitAllowCurrentRereadsPermissions: a write is judged by the
// caller's permissions as they are inside the transaction. A caller whose
// permission was removed after the request's decider was built is refused,
// though that decider still allows; one whose user or token has gone is
// told its credentials are bad; and one granted the permission since is
// allowed.
func TestUnitAllowCurrentRereadsPermissions(t *testing.T) {
	// held is the caller's permissions as stored; the authorizer reads it
	// at each evaluation, as the access module reads its store.
	held := accessapi.ActionRead | accessapi.ActionWrite | accessapi.ActionDelete
	gone := false
	var calls []string
	a := authority.Authority{
		Authenticator: &accessapitest.Authenticator{
			CurrentFunc: func(_ context.Context, p kernel.Principal) (kernel.Principal, error) {
				calls = append(calls, "current")
				if gone {
					return kernel.Principal{}, kernel.ErrNotFound
				}
				return p, nil
			},
		},
		Authorizer: &accessapitest.Authorizer{DecideFunc: func(_ context.Context, s accessapi.Subject, _ bool) (accessapi.Decider, error) {
			calls = append(calls, "decide "+s.Name)
			return holding(onVersion, held), nil
		}},
		Projects: &accessapitest.Projects{GuardFunc: func(context.Context) error {
			calls = append(calls, "guard")
			return nil
		}},
	}
	// The request was admitted while the caller held all three actions.
	request := as(holding(onVersion, held))
	for _, op := range []authority.Operation{authority.Create, authority.Delete} {
		if err := a.AllowCurrent(request, version, op); err != nil {
			t.Fatalf("operation %d with its permissions = %v", op, err)
		}
	}
	// The guard is taken first, then the credential is rechecked, then the
	// permissions are evaluated.
	if want := []string{"guard", "current", "decide alice"}; !slices.Equal(calls[:3], want) {
		t.Fatalf("calls %v, want %v first", calls, want)
	}

	// Delete is removed. The request's decider still allows it.
	held &^= accessapi.ActionDelete
	if err := a.Allow(request, version, authority.Delete); err != nil {
		t.Fatalf("the request's decider = %v, want it to allow still", err)
	}
	if err := a.AllowCurrent(request, version, authority.Delete); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("delete after the permission was removed = %v, want forbidden", err)
	}
	if err := a.AllowCurrent(request, version, authority.Create); err != nil {
		t.Fatalf("create, whose permission stays = %v", err)
	}
	// Read is removed, which every operation needs.
	held &^= accessapi.ActionRead
	for op := range needs {
		if err := a.AllowCurrent(request, version, op); !errors.Is(err, kernel.ErrForbidden) {
			t.Fatalf("operation %d after read was removed = %v, want forbidden", op, err)
		}
	}
	// A permission granted since the request was admitted counts as well.
	held = accessapi.ActionRead | accessapi.ActionExecute
	if err := a.Allow(request, version, authority.Distribute); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("the request's decider on distribute = %v, want forbidden", err)
	}
	if err := a.AllowCurrent(request, version, authority.Distribute); err != nil {
		t.Fatalf("distribute after the permission was granted = %v", err)
	}

	// The user or token has gone: the permissions are not read at all.
	gone, calls = true, nil
	if err := a.AllowCurrent(request, version, authority.Distribute); !errors.Is(err, kernel.ErrBadCredentials) {
		t.Fatalf("a caller whose user has gone = %v, want bad credentials", err)
	}
	if want := []string{"guard", "current"}; !slices.Equal(calls, want) {
		t.Fatalf("calls %v, want %v", calls, want)
	}
}

// TestUnitAllowCurrentFailures: AllowCurrent names each thing that stops
// it, for a user's credential and a registry token's alike.
func TestUnitAllowCurrentFailures(t *testing.T) {
	errBroken := errors.New("broken")
	type world struct {
		guardErr, currentErr, decideErr error
		registry, noDecider             bool
	}
	run := func(w world) ([]string, error) {
		var calls []string
		recheck := func(call string) func(context.Context, kernel.Principal) (kernel.Principal, error) {
			return func(_ context.Context, p kernel.Principal) (kernel.Principal, error) {
				calls = append(calls, call)
				p.Name = "alice-now"
				return p, w.currentErr
			}
		}
		a := authority.Authority{
			Authenticator: &accessapitest.Authenticator{
				CurrentFunc: recheck("current"), CurrentRegistryFunc: recheck("current registry"),
			},
			Authorizer: &accessapitest.Authorizer{DecideFunc: func(_ context.Context, s accessapi.Subject, _ bool) (accessapi.Decider, error) {
				calls = append(calls, "decide "+s.Name)
				if w.noDecider {
					return nil, w.decideErr
				}
				return &accessapitest.Decider{Admin: true}, w.decideErr
			}},
			Projects: &accessapitest.Projects{GuardFunc: func(context.Context) error {
				calls = append(calls, "guard")
				return w.guardErr
			}},
		}
		p := kernel.Principal{Name: "alice"}
		if w.registry {
			p.Registry = &kernel.RegistryAccess{}
		}
		return calls, a.AllowCurrent(kernel.WithPrincipal(context.Background(), p), version, authority.Create)
	}
	for _, c := range []struct {
		name  string
		w     world
		calls []string
		want  error
	}{
		{"allowed", world{}, []string{"guard", "current", "decide alice-now"}, nil},
		{"a registry token", world{registry: true}, []string{"guard", "current registry", "decide alice-now"}, nil},
		{"the guard fails", world{guardErr: errBroken}, []string{"guard"}, errBroken},
		{"the user or token is gone", world{currentErr: kernel.ErrNotFound}, []string{"guard", "current"}, kernel.ErrBadCredentials},
		{"the credential is refused", world{currentErr: kernel.ErrBadCredentials}, []string{"guard", "current"}, kernel.ErrBadCredentials},
		{"the credential cannot be read", world{currentErr: errBroken}, []string{"guard", "current"}, errBroken},
		{"the permissions cannot be read", world{decideErr: errBroken}, []string{"guard", "current", "decide alice-now"}, errBroken},
		{"no decider", world{noDecider: true}, []string{"guard", "current", "decide alice-now"}, kernel.ErrForbidden},
	} {
		calls, err := run(c.w)
		if !errors.Is(err, c.want) || !slices.Equal(calls, c.calls) {
			t.Errorf("%s: calls %v, error %v; want %v, %v", c.name, calls, err, c.calls, c.want)
		}
	}

	// Current gives the decider the same steps end at, and AllowBy asks it:
	// a write with several questions evaluates the permissions once.
	guarded := current(&accessapitest.Decider{Admin: true})
	d, err := guarded.Current(kernel.WithPrincipal(context.Background(), kernel.Principal{Name: "alice"}))
	if err != nil || d == nil || authority.AllowBy(d, version, authority.Promote) != nil {
		t.Errorf("Current = %v, %v", d, err)
	}
	if err := authority.AllowBy(holding(onVersion, accessapi.ActionRead), version, authority.Promote); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("AllowBy without the action = %v, want forbidden", err)
	}
	if err := authority.AllowBy(nil, version, authority.Read); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("AllowBy without a decider = %v, want forbidden", err)
	}
	if d, err := guarded.Current(context.Background()); !errors.Is(err, kernel.ErrUnauthenticated) || d != nil {
		t.Errorf("Current without a caller = %v, %v", d, err)
	}

	// Without a caller there is no one to judge, and without the access
	// module's services nothing to judge with. No guard is no obstacle.
	if err := current(&accessapitest.Decider{Admin: true}).AllowCurrent(context.Background(), version, authority.Read); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("no caller = %v, want unauthenticated", err)
	}
	ctx := kernel.WithPrincipal(context.Background(), kernel.Principal{Name: "alice"})
	for name, a := range map[string]authority.Authority{
		"no authenticator": {Authorizer: &accessapitest.Authorizer{}},
		"no authorizer":    {Authenticator: &accessapitest.Authenticator{}},
	} {
		if err := a.AllowCurrent(ctx, version, authority.Read); !errors.Is(err, apierror.ErrNotImplemented) {
			t.Errorf("%s = %v, want not implemented", name, err)
		}
	}
	unguarded := current(&accessapitest.Decider{Admin: true})
	unguarded.Projects = nil
	if err := unguarded.AllowCurrent(ctx, version, authority.Read); err != nil {
		t.Errorf("no project guard = %v", err)
	}
}
