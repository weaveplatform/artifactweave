package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/build"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	corepeer "github.com/weaveplatform/artifactweave/internal/federation/core/peer"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/apilimit"
	"github.com/weaveplatform/artifactweave/internal/platform/gen/operations"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// limitOptions are the values the request-limit middleware takes from the
// router, which builds them from the code that owns each request kind.
type limitOptions struct {
	// Operations finds the spec operation a request addresses, whose x-cost
	// is the class admission charges it under (limitOptions.cost).
	Operations *operations.Index
	// Health reports the probes, which pass every limit so that a busy
	// server still answers its health checks. Admission asks it only of a
	// request no spec operation addresses, such as the router's own probes;
	// a spec probe declares x-cost exempt.
	Health func(*http.Request) bool
	// Recovery reports the administrative recovery API's requests, which
	// take the small reserved recovery lane (apilimit.Service.EnterRecovery)
	// instead of the shared limits, so that an administrator can still reach
	// it when those are exhausted. Like Health, it decides only for a
	// request no spec operation addresses; the spec's recovery operations
	// declare x-cost recovery.
	Recovery func(*http.Request) bool
	// Limits is the request-limit service (RouterConfig.RequestLimits).
	Limits *apilimit.Service
}

// requestLimiter serves the request-limit middleware. It reads the router's
// configuration rather than a handler partial's, because the resource
// budgets charge projects and repositories of every module's routes.
type requestLimiter struct {
	cfg RouterConfig
}

// limitIngress admits each request to the process's concurrency and
// authentication limits before authentication runs.
func (s requestLimiter) limitIngress(o limitOptions) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch o.cost(r) {
			case costExempt:
				next.ServeHTTP(w, r)
				return
			case costRecovery:
				release, decision, err := o.Limits.EnterRecovery(r.Context())
				if decision.Policy != "" {
					setLimitHeaders(w, decision)
				}
				if err != nil {
					writeLimitError(w, r, err)
					return
				}
				if !decision.Allowed {
					writeLimitDecision(w, r, decision)
					return
				}
				defer release()
				next.ServeHTTP(w, r)
				return
			case costTelemetry:
				// Scrapes share the authentication allowance even while every permit is held.
			default:
				release, err := o.Limits.Enter(r.Context())
				if err != nil {
					writeLimitError(w, r, err)
					return
				}
				defer release()
			}
			decision, err := o.Limits.Authentication(r.Context())
			if err != nil {
				writeLimitError(w, r, err)
				return
			}
			if !decision.Allowed {
				writeLimitDecision(w, r, decision)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// peerPrincipal prefixes a peer's instance id to name its request budget.
// The slash keeps it apart from every user name, which identity's
// validName refuses one in.
const peerPrincipal = "peer/"

// limitPrincipal admits an authenticated request to its principal's
// budget and, for an expensive one, to the expensive lane.
func (s requestLimiter) limitPrincipal(o limitOptions) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cost := o.cost(r)
			if cost == costExempt || cost == costRecovery || cost == costTelemetry {
				next.ServeHTTP(w, r)
				return
			}
			p, authenticated := kernel.FromContext(r.Context())
			name := "anonymous"
			if authenticated && !p.Anonymous {
				name = p.Name
			}
			// A peer carries no user credential: peerGuard has verified its
			// signature, so its budget is its own instance's, not the
			// anonymous user's, which every peer would otherwise share.
			if peer, ok := corepeer.Caller(r.Context()); ok {
				name = peerPrincipal + peer.InstanceID
			}
			scope := apilimit.Scope{Principal: name, Expensive: cost == costExpensive}
			if err := s.budgetResources(r, p, &scope); err != nil {
				writeLimitError(w, r, err)
				return
			}
			decision, err := o.Limits.Admit(r.Context(), scope)
			if err != nil {
				writeLimitError(w, r, err)
				return
			}
			setLimitHeaders(w, decision)
			if !decision.Allowed {
				writeLimitDecision(w, r, decision)
				return
			}
			if scope.Expensive {
				release, err := o.Limits.EnterExpensive(r.Context(), name)
				if err != nil {
					writeLimitError(w, r, err)
					return
				}
				defer release()
				ctx, cancel := context.WithTimeout(
					r.Context(),
					o.Limits.Options().ExpensiveTimeout,
				)
				defer cancel()
				r = r.WithContext(ctx)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// expensiveRequest is the path rule set that admitted every request before
// the specs declared x-cost. Admission asks it only of a request no spec
// operation addresses (limitOptions.cost): a hand-written alias, a native
// protocol route, a deeper path a hand-written route's wildcard serves, and
// a 404 or 405, a HEAD of a JFrog Router probe among them. A HEAD that the
// router answers through a GET route reaches admission as that GET
// (middleware.HeadAsGet), so the GET's operation or path rule decides it. The write rule,
// the archive and vcs prefixes, the two suffixes and the storage list rule
// still decide routes the router serves; the other prefixes and the three
// exact paths now decide only requests no route serves. Those are kept so
// that a 404 or 405 is charged to the allowance, and reports the rate
// headers, it was before. TestAccAdmissionCostAgreesWithServedRoutes holds
// the rules to the spec's class where a hand-written route serves a spec
// operation under a pattern of its own.
func expensiveRequest(r *http.Request) bool {
	p := r.URL.Path
	// The jfconnect metrics the JFrog CLI posts after each command, which no
	// spec declares, are read and dropped like the usage report it posts
	// beside them, which the spec declares ordinary (decision 0043, "Classes
	// moved since").
	if r.Method == http.MethodPost && p == "/jfconnect/api/v1/backoffice/metrics/log" {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && strings.Contains(p, "/api/") {
		return true
	}
	for _, prefix := range []string{
		"/artifactory/api/search/", "/artifactory/api/archive/", "/artifactory/api/import/",
		"/artifactory/api/export/", "/artifactory/api/artifactexport/", "/artifactory/api/vcs/",
		"/artifactory/api/build", "/artifactory/api/system/storage/", "/artifactory/api/trash/",
	} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	switch p {
	case "/artifactory/api/repositories",
		"/artifactory/api/security/users",
		"/artifactory/api/security/groups":
		return true
	}
	return strings.HasSuffix(p, "/reindex") || strings.HasSuffix(p, "/move-archives") ||
		strings.HasPrefix(p, "/artifactory/api/storage/") && r.URL.Query().Has("list")
}

// Resource quotas are charged only for existing resources visible to this
// authenticated principal. Invented query/path labels cannot allocate counters
// or exhaust another account's repository quota.
func (s requestLimiter) budgetResources(
	r *http.Request,
	p kernel.Principal,
	scope *apilimit.Scope,
) error {
	d, _ := accessapi.DeciderFrom(r.Context())
	if d == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.RequestLimits.Options().BudgetTimeout)
	defer cancel()
	project := ""
	if strings.HasPrefix(r.URL.Path, "/artifactory/api/build") {
		project = build.ProjectKey(r.URL.Query().Get("project"))
	}
	if project != "" && len(project) <= 128 {
		_, adminErr := kernel.RequireAdmin(ctx)
		memberErr := s.cfg.Access.Projects.Member(ctx, project, p.Name)
		if memberErr != nil && !errors.Is(memberErr, kernel.ErrNotFound) {
			return fmt.Errorf("budget project membership: %w", memberErr)
		}
		if adminErr == nil || memberErr == nil {
			if err := s.cfg.Access.Projects.Exists(ctx, project); err == nil {
				scope.Project = project
			} else if !errors.Is(err, kernel.ErrNotFound) {
				return fmt.Errorf("budget project: %w", err)
			}
		}
	}
	key := budgetRepository(r)
	if key == "" || len(key) > 255 {
		return nil
	}
	key, _ = model.ResolveRepoKey(key)
	c, err := s.cfg.Store.Repos().Get(ctx, key)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("budget repository: %w", err)
	}
	if (itemkit.Access{Decider: d}).Visible(c) {
		scope.Repository = c.Key
		// A query parameter cannot redirect a repository's project accounting.
		scope.Project = c.ProjectKey
	}
	return nil
}

func budgetRepository(r *http.Request) string {
	path, ok := strings.CutPrefix(r.URL.EscapedPath(), "/artifactory/")
	if !ok {
		return ""
	}
	parts := strings.Split(path, "/")
	key := ""
	if parts[0] != "api" {
		// Artifact routes allow matrix properties after the repository name.
		// Strip those before unescaping, preserving an encoded semicolon in
		// an actual name, just as pkgroute.ParsePath does.
		key, _, _ = strings.Cut(parts[0], ";")
	} else if len(parts) >= 3 {
		switch parts[1] {
		case "storage",
			"repositories",
			"npm",
			"pypi",
			"nuget",
			"helm",
			"go",
			"terraform",
			"docker",
			"vcs",
			"cran",
			"conda",
			"huggingfaceml",
			"ansible",
			"chef",
			"puppet",
			"nix":
			key = parts[2]
		case "build", "builds":
			key = model.BuildInfoRepo(build.ProjectKey(r.URL.Query().Get("project")))
		}
	}
	if key == "" {
		return r.URL.Query().Get("repo")
	}
	decoded, err := url.PathUnescape(key)
	if err != nil {
		return ""
	}
	return decoded
}

func limitSeconds(d time.Duration) int { return max(1, int((d+time.Second-1)/time.Second)) }

func setLimitHeaders(w http.ResponseWriter, d apilimit.Decision) {
	w.Header().Set("RateLimit-Policy", fmt.Sprintf("%q;q=%d;w=60", d.Policy, d.Limit))
	w.Header().
		Set("RateLimit", fmt.Sprintf("%q;r=%d;t=%d", d.Policy, d.Remaining, limitSeconds(d.ResetAfter)))
}

func writeLimitDecision(w http.ResponseWriter, r *http.Request, d apilimit.Decision) {
	setLimitHeaders(w, d)
	e := apierror.New(http.StatusTooManyRequests, "API request limit exceeded")
	e.RetryAfterSeconds = limitSeconds(d.RetryAfter)
	apierror.Write(w, errorProfileFor(r.URL.Path), e)
}

func writeLimitError(w http.ResponseWriter, r *http.Request, err error) {
	status, message := http.StatusServiceUnavailable, "API admission is temporarily unavailable"
	if errors.Is(err, apilimit.ErrBusy) {
		status, message = http.StatusTooManyRequests, "API concurrent work limit exceeded"
	} else {
		httpkit.NoteCause(r.Context(), err)
	}
	e := apierror.New(status, message)
	e.RetryAfterSeconds = 1
	apierror.Write(w, errorProfileFor(r.URL.Path), e)
}
