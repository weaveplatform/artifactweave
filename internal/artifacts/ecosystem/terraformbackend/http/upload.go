package terraformbackendhttp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/terraformstate"
	tfbe "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraformbackend"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
)

const (
	uploadPurpose  = "terraform-backend-upload"
	uploadLifetime = 10 * time.Minute
)

var (
	forbidden = apierror.New(403, "Invalid or expired Terraform state upload URL")
	encoding  = base64.RawURLEncoding
)

type claims struct {
	ID      string `json:"id"`
	Subject string `json:"sub"`
	MD5     string `json:"md5"`
	Serial  int64  `json:"serial"`
	Record  int64  `json:"record"`
	Created int64  `json:"created"`
	Issued  int64  `json:"iat"`
	Expires int64  `json:"exp"`
	// Keep a token's original ceiling: looking up only its user's current
	// permissions would silently turn a scoped capability into a full grant.
	Scope    *string              `json:"scope,omitempty"`
	Identity kernel.TokenIdentity `json:"identity,omitempty"`
	accessapi.ProjectScope
}

func (h handler) uploadURL(
	r *http.Request,
	st terraformstate.State,
	ws terraformstate.Workspace,
	p kernel.Principal,
	md5 string,
) (string, error) {
	identity, err := h.capabilityIdentity(r, p)
	if err != nil {
		return "", err
	}
	now := h.o.Now()
	expiry := now.Add(uploadLifetime)
	if !p.TokenExpires.IsZero() && p.TokenExpires.Before(expiry) {
		expiry = p.TokenExpires
	}
	c := claims{
		ID:           st.ID(),
		Subject:      p.Name,
		MD5:          md5,
		Serial:       st.Meta.Serial,
		Record:       ws.RecordID,
		Created:      ws.Created.UnixMilli(),
		Issued:       now.Unix(),
		Expires:      expiry.Unix(),
		Scope:        scopeText(p),
		Identity:     identity,
		ProjectScope: accessapi.ProjectScopeOf(p),
	}
	raw, _ := json.Marshal(c)
	body := encoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, h.o.Keys.Derive(uploadPurpose))
	_, _ = mac.Write([]byte(body))
	token := body + "." + encoding.EncodeToString(mac.Sum(nil))
	return baseurl.From(
		r.Context(),
	) + Prefix + "/state-versions/" + url.PathEscape(
		st.ID(),
	) + "/content?token=" + token, nil
}

func (h handler) verify(raw, id string) (claims, bool) {
	var c claims
	if h.o.Keys == nil {
		return c, false
	}
	body, sig, ok := strings.Cut(raw, ".")
	if !ok {
		return c, false
	}
	signature, err := encoding.DecodeString(sig)
	if err != nil {
		return c, false
	}
	mac := hmac.New(sha256.New, h.o.Keys.Derive(uploadPurpose))
	_, _ = mac.Write([]byte(body))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return c, false
	}
	data, err := encoding.DecodeString(body)
	if err != nil || json.Unmarshal(data, &c) != nil {
		return c, false
	}
	now := h.o.Now().Unix()
	return c, c.ID == id && c.Subject != "" && c.Issued <= now && c.Expires > now &&
		c.Expires-c.Issued <= int64(uploadLifetime/time.Second)
}

// WriteState buffers the complete state for validation and sealing. Limit
// the raw upload independently of both JSON envelopes and management routes.
const rawStateLimit = 64 << 20

func (h handler) upload(w http.ResponseWriter, r *http.Request) (result, error) {
	cl, ok := h.verify(r.URL.Query().Get("token"), parameter(r, "id"))
	if !ok {
		return result{}, forbidden
	}
	id, ms, ok := tfbe.SplitStateID(cl.ID)
	if !ok {
		return result{}, forbidden
	}
	c, ws, err := h.states.ResolveWorkspace(r.Context(), id)
	if err != nil {
		return result{}, err //nolint:wrapcheck // storage errors retain their typed API status
	}
	if ws.Created.UnixMilli() != cl.Created || ws.RecordID != cl.Record {
		return result{}, forbidden
	}
	if err := h.authorizeUpload(r, c, ws.Name, cl); err != nil {
		return result{}, err //nolint:wrapcheck // storage errors retain their typed API status
	}
	_, err = h.states.WriteState(r.Context(), c, ws.Name, terraformstate.StateWrite{
		CheckCurrent: func(ctx context.Context) error {
			return h.authorizeUpload(r.WithContext(ctx), c, ws.Name, cl)
		},
		WorkspaceRecordID: cl.Record,
		Ms:                ms,
		Body:              http.MaxBytesReader(w, r.Body, rawStateLimit),
		MD5:               cl.MD5,
		Serial:            cl.Serial,
		By:                cl.Subject,
	})
	return result{
		status: 200,
	}, err //nolint:wrapcheck // storage errors retain their typed API status
}

func (h handler) authorizeUpload(r *http.Request, c repo.Config, name string, cl claims) error {
	ctx := r.Context()
	if h.o.Projects != nil {
		if err := h.o.Projects.Guard(ctx); err != nil {
			return fmt.Errorf("terraformbackend: guard upload authority: %w", err)
		}
	}
	u, err := h.uploadUser(r, cl)
	if err != nil {
		return err
	}
	if err := h.o.Restrictions.Check(ctx, u.Name, h.o.Now()); err != nil {
		return fmt.Errorf("terraformbackend: restricted upload: %w", err)
	}

	var scope *kernel.Scope
	if cl.Scope != nil {
		parsed, err := kernel.ParseScope(*cl.Scope)
		if err != nil {
			return forbidden
		}
		scope = &parsed
	}
	subject := (accessapi.Subject{
		Name: u.Name, Admin: u.Admin, Groups: u.Groups, Scope: scope,
	}).WithProjectScope(cl.ProjectScope)
	// Named-group tokens act through their named groups even when the user
	// is not a member, as accessapi.SubjectOf does for bearer requests.
	if scope != nil {
		for _, entry := range scope.Entries {
			if entry.Kind == kernel.ScopeGroups {
				subject.Groups = append(subject.Groups, entry.Names...)
			}
		}
	}
	access, err := h.o.Authorizer.Decide(ctx, subject, false)
	if err != nil {
		return fmt.Errorf("terraformbackend: upload permissions: %w", err)
	}
	if !access.Allows(
		accessapi.ResourceArtifact,
		port.Target(c),
		tfbe.LatestPath(name),
		terraformstate.ChangeActions,
	) {
		return forbidden
	}
	return nil
}

func scopeText(p kernel.Principal) *string {
	if scope := accessapi.SubjectOf(p).Scope; scope != nil {
		text := scope.String()
		return &text
	}
	return nil
}

// Capability identities follow the same resolution as access tokens: a
// synthetic identity never becomes a same-named stored account; a transient
// one uses the current auto-join groups only while no stored account exists.
func (h handler) uploadUser(r *http.Request, cl claims) (accessapi.UserInfo, error) {
	if cl.Identity == kernel.IdentitySynthetic {
		return accessapi.UserInfo{Name: cl.Subject}, nil
	}
	ctx := r.Context()
	u, err := h.o.Identity.User(ctx, cl.Subject)
	if errors.Is(err, kernel.ErrNotFound) && cl.Identity == kernel.IdentityTransient {
		groups, err := h.o.Identity.AutoJoinGroups(ctx)
		if err != nil {
			return u, fmt.Errorf("terraformbackend: upload auto-join groups: %w", err)
		}
		return accessapi.UserInfo{Name: cl.Subject, Groups: groups}, nil
	}
	if errors.Is(err, kernel.ErrNotFound) || err == nil && !u.Enabled() {
		return u, forbidden
	}
	if err != nil {
		return u, fmt.Errorf("terraformbackend: upload user: %w", err)
	}
	return u, nil
}

func (h handler) capabilityIdentity(
	r *http.Request,
	p kernel.Principal,
) (kernel.TokenIdentity, error) {
	if p.Identity != kernel.IdentityTransient {
		return p.Identity, nil
	}
	_, err := h.o.Identity.User(r.Context(), p.Name)
	if errors.Is(err, kernel.ErrNotFound) {
		return kernel.IdentityTransient, nil
	}
	if err != nil {
		return "", fmt.Errorf("terraformbackend: capability identity: %w", err)
	}
	// A capability issued for a stored account stops when that account is
	// deleted. It must not silently become a transient-user capability.
	return kernel.IdentityStored, nil
}
