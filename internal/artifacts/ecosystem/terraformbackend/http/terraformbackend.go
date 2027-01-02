package terraformbackendhttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/terraformstate"
	tfbe "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraformbackend"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// Prefix is the service URL advertised by Terraform discovery.
const (
	Prefix    = "/artifactory/api/terraform/remote/v2"
	mediaType = "application/vnd.api+json"
	bodyLimit = 64 << 20
)

// Options supplies the shared item service, keyring and fault recorder, and
// the access contracts that re-evaluate a state upload capability's user
// when the capability is used (decision 0041). The contracts read through
// the request's context, so a server binds them over the store Items
// serves. Now is a test clock; nil uses the wall clock.
type Options struct {
	Items *item.Service
	Keys  *crypt.Keyring
	Now   func() time.Time
	Fault func(*http.Request, error)
	// Authorizer evaluates the permissions of the user a state upload
	// capability names, within the token scope the capability keeps.
	Authorizer accessapi.Authorizer
	// Identity reads the account a state upload capability names, and the
	// auto-join groups of a transient user that has none.
	Identity accessapi.Identity
	// Restrictions checks the API restriction of the user a state upload
	// capability names, at upload time.
	Restrictions accessapi.Restrictions
	// CurrentAccess refreshes ordinary request credentials inside publication.
	// Projects fences signed upload capability checks before workspace locks.
	CurrentAccess func(context.Context) (kernel.Principal, accessapi.Decider, error)
	Projects      accessapi.Projects
}

type (
	handler struct {
		o      Options
		states *terraformstate.Service
	}
	result struct {
		status int
		body   any
	}
	endpoint func(http.ResponseWriter, *http.Request) (result, error)
)

// IsPath reports whether a request belongs to this API, including its root.
func IsPath(path string) bool { return path == Prefix || strings.HasPrefix(path, Prefix+"/") }

// SkipsAuthentication admits only the probe and the capability upload.
// Checking the full route keeps a query token from bypassing another API.
func SkipsAuthentication(r *http.Request) bool {
	if r.Method == http.MethodGet && r.URL.EscapedPath() == Prefix+"/ping" {
		return true
	}
	return r.Method == http.MethodPut && uploadPath(r.URL.EscapedPath())
}

func uploadPath(path string) bool {
	rest, ok := strings.CutPrefix(path, Prefix+"/state-versions/")
	id, end, found := strings.Cut(rest, "/")
	return ok && found && id != "" && end == "content"
}

// Register mounts the API with explicit chi routes. The backend resolves
// workspace IDs against both repository and workspace existence; the registry
// router's repository-only resolution would choose the wrong ambiguous ID.
func Register(r chi.Router, o Options) {
	if o.Now == nil {
		o.Now = time.Now
	}
	h := handler{o: o, states: &terraformstate.Service{Items: o.Items, Keys: o.Keys, Now: o.Now}}
	if o.CurrentAccess != nil {
		h.states.CheckCurrent = func(ctx context.Context, c repo.Config, path string, folder bool, want accessapi.Actions) error {
			p, d, err := o.CurrentAccess(ctx)
			if err != nil {
				return err
			}
			if d == nil {
				return kernel.ErrForbidden
			}
			r := (&http.Request{Method: http.MethodPost}).WithContext(accessapi.WithCaller(ctx, p, d))
			return require(r, c, path, want, folder)
		}
	}
	r.Route(Prefix, func(r chi.Router) {
		missing := func(w http.ResponseWriter, r *http.Request) {
			h.error(w, r, apierror.New(404, "Terraform backend operation not found"))
		}
		r.NotFound(missing)
		r.MethodNotAllowed(missing)
		r.Get(
			"/ping",
			func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
		)
		r.Get("/account/details", h.wrap(h.account))
		r.Get("/organizations/{repo}", h.wrap(h.organization))
		r.Get("/organizations/{repo}/entitlement-set", h.wrap(h.entitlements))
		r.Get("/organizations/{repo}/workspaces", h.wrap(h.workspaces))
		r.Post("/organizations/{repo}/workspaces", h.wrap(h.createWorkspace))
		r.Get("/organizations/{repo}/workspaces/{name}", h.wrap(h.workspace))
		r.Delete("/organizations/{repo}/workspaces/{name}", h.wrap(h.deleteWorkspace))
		r.Get("/workspaces/{id}", h.wrap(h.workspace))
		r.Delete("/workspaces/{id}", h.wrap(h.deleteWorkspace))
		r.Post("/workspaces/{id}/actions/lock", h.wrap(h.lock))
		r.Post("/workspaces/{id}/actions/unlock", h.wrap(h.unlock))
		r.Post("/workspaces/{id}/actions/force-unlock", h.wrap(h.forceUnlock))
		r.Get("/workspaces/{id}/current-state-version", h.wrap(h.currentState))
		r.Post("/workspaces/{id}/state-versions", h.wrap(h.createState))
		r.Get("/state-versions", h.wrap(h.statesList))
		r.Get("/state-versions/{id}", h.wrap(h.state))
		r.Get("/state-versions/{id}/download", h.wrap(h.download))
		r.Put("/state-versions/{id}/content", h.wrap(h.upload))
	})
}

func (h handler) wrap(f endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !SkipsAuthentication(r) {
			if _, err := kernel.RequireAuthenticated(r.Context()); err != nil {
				h.error(w, r, err)
				return
			}
		}
		if h.o.Items == nil || h.o.Items.Store == nil {
			h.error(w, r, apierror.ErrNotImplemented)
			return
		}
		out, err := f(w, r)
		if err != nil {
			h.error(w, r, err)
			return
		}
		if out.status == 0 {
			return
		}
		w.Header().Set("Content-Type", mediaType)
		w.Header().Set("Cache-Control", "private, no-store")
		w.WriteHeader(out.status)
		if out.body != nil {
			_ = json.NewEncoder(w).Encode(out.body)
		}
	}
}

func (h handler) error(w http.ResponseWriter, r *http.Request, err error) {
	var locked *terraformstate.LockedError
	var unlocked *terraformstate.NotLockedError
	var invalid *terraformstate.InvalidStateError
	var large *http.MaxBytesError
	switch {
	case errors.Is(err, terraformstate.ErrWorkspaceChanged):
		err = forbidden
	case errors.Is(err, kernel.ErrNotFound):
		// One body for all: changeable answers a caller without rights as
		// if the workspace were missing.
		err = apierror.New(404, "Not Found")
	case errors.Is(err, terraformstate.ErrTaken),
		errors.Is(err, terraformstate.ErrInvalidName),
		errors.As(err, &invalid):
		err = apierror.New(422, err.Error())
	case errors.Is(err, terraformstate.ErrWritten),
		errors.As(err, &locked),
		errors.As(err, &unlocked):
		err = apierror.New(409, err.Error())
	case errors.As(err, &large):
		err = apierror.New(413, "Request body is too large")
	}
	var typed *apierror.Error
	if !errors.As(err, &typed) {
		if h.o.Fault != nil {
			h.o.Fault(r, err)
		}
		err = httpkit.MarkBusy(err, err)
	}
	httpkit.WriteErrProfile(w, r, apierror.ProfileTerraformBackend, err)
}

func decode(w http.ResponseWriter, r *http.Request, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, bodyLimit))
	if err := d.Decode(v); err != nil {
		return decodeError(err)
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		if err == nil {
			return apierror.New(400, "Expected one JSON:API document")
		}
		return decodeError(err)
	}
	return nil
}

func decodeError(err error) error {
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		return err
	}
	return apierror.New(400, "Invalid JSON:API document")
}

func parameter(r *http.Request, name string) string {
	s, _ := url.PathUnescape(chi.URLParam(r, name))
	return s
}

func can(r *http.Request, c repo.Config, path string, action accessapi.Actions, folder bool) bool {
	p, ok := kernel.FromContext(r.Context())
	d, _ := accessapi.DeciderFrom(r.Context())
	if !ok || p.Anonymous || d == nil {
		return false
	}
	target := port.Target(c)
	if folder {
		return d.AllowsFolder(accessapi.ResourceArtifact, target, path, action)
	}
	return d.Allows(accessapi.ResourceArtifact, target, path, action)
}

func require(
	r *http.Request,
	c repo.Config,
	path string,
	action accessapi.Actions,
	folder bool,
) error {
	if !can(r, c, path, action, folder) {
		return kernel.ErrForbidden
	}
	return nil
}
func caller(r *http.Request) string { p, _ := kernel.FromContext(r.Context()); return p.Name }
func (h handler) repository(r *http.Request) (repo.Config, error) {
	c, err := h.states.Repository(r.Context(), parameter(r, "repo"))
	if err != nil {
		return c, fmt.Errorf("terraformbackend: organization: %w", err)
	}
	return c, nil
}

// changeable resolves the workspace a lock change or a state write names,
// for a caller with terraformstate.ChangeActions on the file at names. Any
// other caller gets JFrog 7.184.0's 404 rather than a 403: the answer to a
// workspace that does not exist.
func (h handler) changeable(
	r *http.Request,
	at func(string) string,
) (repo.Config, terraformstate.Workspace, error) {
	c, ws, err := h.states.ResolveWorkspace(r.Context(), parameter(r, "id"))
	if err != nil {
		return c, ws, fmt.Errorf("terraformbackend: workspace: %w", err)
	}
	if !can(r, c, at(ws.Name), terraformstate.ChangeActions, false) {
		return c, ws, terraformstate.ErrNoWorkspace
	}
	return c, ws, nil
}

func (h handler) resolveWorkspace(
	r *http.Request,
	action accessapi.Actions,
) (repo.Config, terraformstate.Workspace, error) {
	var c repo.Config
	var ws terraformstate.Workspace
	var err error
	if id := parameter(r, "id"); id != "" {
		c, ws, err = h.states.ResolveWorkspace(r.Context(), id)
	} else {
		c, err = h.repository(r)
		if err == nil {
			ws, err = h.states.Workspace(r.Context(), c, parameter(r, "name"))
		}
	}
	if err == nil {
		err = require(r, c, tfbe.Folder(ws.Name), action, true)
	}
	return c, ws, err
}

func resource(kind, id string, attrs map[string]any) map[string]any {
	return map[string]any{"type": kind, "id": id, "attributes": attrs}
}
func document(status int, data any) result { return result{status, map[string]any{"data": data}} }
