package source_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

type backend func(context.Context, source.Request, source.Permit) (source.Result, error)

func (f backend) Read(
	ctx context.Context,
	q source.Request,
	p source.Permit,
) (source.Result, error) {
	return f(ctx, q, p)
}

func identity(context.Context, repo.Config) (artmodel.SourceIdentity, error) {
	return artmodel.SourceIdentity{
		Kind:       artmodel.ExternalHTTP,
		Repository: "created-1",
		ID:         "source-1",
		Generation: "revision-1",
	}, nil
}

func request(t *testing.T, scope string) source.Request {
	t.Helper()
	st := inmem.New()
	ctx := t.Context()
	if err := st.Permissions().
		Create(ctx, accesstest.Permission{Name: "read", Resources: map[accessapi.ResourceType]accesstest.Resource{
			accessapi.ResourceArtifact: {
				Actions: accesstest.Grants{
					Users: map[string]accessapi.Actions{"reader": accessapi.ActionRead},
				},
				Targets: map[string]accesstest.Target{"up": {Include: []string{"**"}}},
			},
		}}); err != nil {
		t.Fatal(err)
	}
	subject := accessapi.Subject{Name: "reader"}
	if scope != "" {
		sc, err := kernel.ParseScope(scope)
		if err != nil {
			t.Fatal(err)
		}
		subject.Scope = &sc
	}
	access, err := accesstest.Over(t, st).Decide(ctx, subject, false)
	if err != nil {
		t.Fatal(err)
	}
	return source.Request{
		Repo:    repo.Config{Key: "up", Class: repo.Remote},
		Subject: subject,
		Access:  access,
		Resource: source.Resource{
			Kind:        source.ResourceKindArtifact,
			Path:        "a.pkg",
			EscapedPath: "a.pkg",
			Method:      http.MethodGet,
		},
	}
}

type body struct {
	io.Reader
	closes atomic.Int32
	closed chan struct{}
}

func (b *body) Close() error {
	if b.closes.Add(1) == 1 && b.closed != nil {
		close(b.closed)
	}
	return nil
}

func stream(b io.ReadCloser) source.Result {
	return source.Result{
		Stream: &source.Stream{
			Body:           b,
			Status:         200,
			Representation: source.Representation{Size: -1},
		},
	}
}

func itemResult() source.Result {
	return source.Result{Item: &artmodel.Item{RepoKey: "up", Name: "a.pkg", Cached: true}}
}

func TestUnitReadIntentsAndRepresentations(t *testing.T) {
	for _, kind := range []source.ResourceKind{source.ResourceKindArtifact, source.ResourceKindMetadata, source.ResourceKindVersions} {
		for _, cache := range []bool{false, true} {
			t.Run(fmt.Sprintf("kind%d/cache%t", kind, cache), func(t *testing.T) {
				q := request(t, "")
				q.Resource.Kind, q.CacheOnly = kind, cache
				q.Resource.EscapedPath, q.Resource.Query, q.Resource.Variant = "a%2epkg", "version=1", "json"
				calls, validates := 0, 0
				read := backend(
					func(_ context.Context, got source.Request, p source.Permit) (source.Result, error) {
						calls++
						if !reflect.DeepEqual(got.Resource, q.Resource) ||
							got.Subject.Name != "reader" ||
							p.Identity.Generation != "revision-1" {
							t.Fatalf("request lost: %+v %+v", got, p)
						}
						if p.UpstreamNetworkAllowed == cache ||
							(p.Intent == source.RetrievalIntentCacheOnly) != cache {
							t.Fatalf("wrong permit %+v", p)
						}
						return itemResult(), nil
					},
				)
				s := &source.Service{
					Resolve:    identity,
					Revalidate: func(context.Context, source.Request, source.Permit) error { validates++; return nil },
				}
				if cache {
					s.Cache = read
				} else {
					s.HTTP = read
				}
				got, err := s.Read(t.Context(), q)
				if err != nil || got.Item == nil || got.Identity.Generation != "revision-1" ||
					calls != 1 ||
					validates != 2 {
					t.Fatalf(
						"result %+v error %v calls %d validations %d",
						got,
						err,
						calls,
						validates,
					)
				}
			})
		}
	}
}

func TestUnitRefusalsPrecedeSourceLookup(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*source.Request)
	}{
		{"unresolved permission", func(q *source.Request) { q.Access = nil }},
		{"wrong class", func(q *source.Request) { q.Repo.Class = repo.Virtual }},
		{"unknown kind", func(q *source.Request) { q.Resource.Kind = 0 }},
		{"write method", func(q *source.Request) { q.Resource.Method = http.MethodPut }},
		{"root", func(q *source.Request) { q.Resource.Path = "" }},
		{"absolute", func(q *source.Request) { q.Resource.Path = "/a.pkg" }},
		{"traversal", func(q *source.Request) { q.Resource.Path = "../a.pkg" }},
		{"empty segment", func(q *source.Request) { q.Resource.Path = "a//b"; q.Resource.EscapedPath = "" }},
		{"control", func(q *source.Request) { q.Resource.Path = "a\nb" }},
		{"escaped mismatch", func(q *source.Request) { q.Resource.EscapedPath = "../secret" }},
		{"malformed escaped path", func(q *source.Request) { q.Resource.EscapedPath = "%xx" }},
		{"escaped query", func(q *source.Request) { q.Resource.Path = "a?b"; q.Resource.EscapedPath = "a?b" }},
		{"backslash", func(q *source.Request) { q.Resource.Path = "a\\b" }},
		{"blackout", func(q *source.Request) { q.Repo.BlackedOut = new(true) }},
		{"excluded", func(q *source.Request) { q.Repo.ExcludesPattern = new("**") }},
		{"not included", func(q *source.Request) { q.Repo.IncludesPattern = new("other/**") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := request(t, "")
			tc.change(&q)
			s := source.Service{
				Resolve: func(context.Context, repo.Config) (artmodel.SourceIdentity, error) {
					t.Fatal("unauthorized source lookup")
					return artmodel.SourceIdentity{}, nil
				},
			}
			if _, err := s.Read(t.Context(), q); err == nil {
				t.Fatal("read allowed")
			}
		})
	}
	q := request(t, "applied-permissions/user artifact:other:r")
	if _, err := (&source.Service{}).Read(t.Context(), q); !errors.Is(err, source.ErrDenied) {
		t.Fatalf("scope bypass: %v", err)
	}
}

func TestUnitUnsupportedAndUnresolvedSources(t *testing.T) {
	q := request(t, "")
	for _, tc := range []struct {
		name     string
		service  source.Service
		cached   bool
		expected error
	}{
		{"no resolver", source.Service{}, false, source.ErrUnsupported},
		{"no backend", source.Service{Resolve: identity}, false, source.ErrUnsupported},
		{"cache miss never fetches", source.Service{Resolve: identity, HTTP: backend(func(context.Context, source.Request, source.Permit) (source.Result, error) {
			t.Fatal("network from cache only")
			return source.Result{}, nil
		})}, true, kernel.ErrNotFound},
		{"missing repo", source.Service{Resolve: func(context.Context, repo.Config) (artmodel.SourceIdentity, error) {
			return artmodel.SourceIdentity{}, kernel.ErrNotFound
		}}, false, kernel.ErrNotFound},
		{"project source", source.Service{Resolve: func(ctx context.Context, c repo.Config) (artmodel.SourceIdentity, error) {
			id, _ := identity(ctx, c)
			id.Kind = artmodel.ProjectRepository
			return id, nil
		}}, false, source.ErrUnsupported},
		{"incomplete identity", source.Service{Resolve: func(context.Context, repo.Config) (artmodel.SourceIdentity, error) {
			return artmodel.SourceIdentity{Kind: artmodel.ExternalHTTP}, nil
		}}, false, source.ErrUnavailable},
		{"authorization revoked", source.Service{Resolve: identity, Revalidate: func(context.Context, source.Request, source.Permit) error { return source.ErrDenied }}, false, source.ErrDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q.CacheOnly = tc.cached
			if _, err := tc.service.Read(t.Context(), q); !errors.Is(err, tc.expected) {
				t.Fatalf("got %v want %v", err, tc.expected)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (&source.Service{}).Read(ctx, q); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestUnitResultValidationAndSafeErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		result   source.Result
		err      error
		expected error
	}{
		{"neither", source.Result{}, nil, source.ErrInvalidResult},
		{"both", source.Result{Item: itemResult().Item, Stream: stream(io.NopCloser(strings.NewReader("x"))).Stream}, nil, source.ErrInvalidResult},
		{"other repository", source.Result{Item: &artmodel.Item{RepoKey: "secret", Name: "a.pkg", Cached: true}}, nil, source.ErrInvalidResult},
		{"wrong path", source.Result{Item: &artmodel.Item{RepoKey: "up", Name: "b.pkg", Cached: true}}, nil, source.ErrInvalidResult},
		{"not cached", source.Result{Item: &artmodel.Item{RepoKey: "up", Name: "a.pkg"}}, nil, source.ErrInvalidResult},
		{"folder", source.Result{Item: &artmodel.Item{RepoKey: "up", Name: "a.pkg", Cached: true, Folder: true}}, nil, source.ErrInvalidResult},
		{"nil body", source.Result{Stream: &source.Stream{Status: 200}}, nil, source.ErrInvalidResult},
		{"bad size", source.Result{Stream: &source.Stream{Status: 200, Body: io.NopCloser(strings.NewReader("x")), Representation: source.Representation{Size: -2}}}, nil, source.ErrInvalidResult},
		{"bad status", source.Result{Stream: &source.Stream{Status: 404, Body: io.NopCloser(strings.NewReader("x"))}}, nil, source.ErrInvalidResult},
		{"confirmed missing", source.Result{}, fmt.Errorf("secret URL: %w", kernel.ErrNotFound), kernel.ErrNotFound},
		{"unknown fault", source.Result{}, errors.New("https://user:secret@host/path?token=secret"), source.ErrUnavailable},
		{"unexpected upstream status", source.Result{}, &source.HTTPError{Status: 201}, source.ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := source.Service{
				Resolve: identity,
				HTTP: backend(
					func(context.Context, source.Request, source.Permit) (source.Result, error) { return tc.result, tc.err },
				),
			}
			_, err := s.Read(t.Context(), request(t, ""))
			if !errors.Is(err, tc.expected) {
				t.Fatalf("got %v want %v", err, tc.expected)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatal("credential leak")
			}
		})
	}
	for _, status := range []int{401, 403, 429, 500, 502, 504, 599} {
		for _, retry := range []time.Duration{-1, 10 * time.Second, 10 * time.Minute} {
			s := source.Service{
				Resolve: identity,
				HTTP: backend(
					func(context.Context, source.Request, source.Permit) (source.Result, error) {
						return source.Result{}, fmt.Errorf(
							"secret: %w",
							&source.HTTPError{
								Status:     status,
								RetryAfter: retry,
								Kind:       source.FailureKindHTTP,
							},
						)
					},
				),
			}
			_, err := s.Read(t.Context(), request(t, ""))
			var got *source.HTTPError
			if !errors.As(err, &got) || got.Status != status ||
				strings.Contains(err.Error(), "secret") {
				t.Fatalf("bad error %v", err)
			}
			if retry < 0 {
				retry = 0
			}
			if retry > 5*time.Minute {
				retry = 5 * time.Minute
			}
			if got.RetryAfter != retry {
				t.Fatal(got)
			}
		}
	}
}

// TestUnitSafeErrorKeepsHardFailure: a hardFail remote's failure keeps its
// remote and path through the boundary, and the failure it wraps is made
// safe as any other (#2515).
func TestUnitSafeErrorKeepsHardFailure(t *testing.T) {
	s := source.Service{
		Resolve: identity,
		HTTP: backend(func(context.Context, source.Request, source.Permit) (source.Result, error) {
			return source.Result{}, fmt.Errorf("read: %w", &source.HardFailure{
				Repo: "up", Path: "a.pkg", Err: errors.New("dial https://user:secret@host"),
			})
		}),
	}
	_, err := s.Read(t.Context(), request(t, ""))
	var hard *source.HardFailure
	if !errors.As(err, &hard) || hard.Error() != "up: Error in getting information for 'a.pkg'." ||
		!errors.Is(err, source.ErrUnavailable) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("bad error %v", err)
	}
}

func TestUnitStreamOwnershipAndLateFences(t *testing.T) {
	for _, mode := range []string{"returned", "error", "revoked", "generation", "resolver failure", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			b := &body{Reader: strings.NewReader("bytes"), closed: make(chan struct{})}
			resolves, validates := 0, 0
			s := source.Service{
				Resolve: func(ctx context.Context, c repo.Config) (artmodel.SourceIdentity, error) {
					resolves++
					id, _ := identity(ctx, c)
					if resolves > 1 {
						if mode == "generation" {
							id.Generation = "revision-2"
						}
						if mode == "resolver failure" {
							return id, kernel.ErrNotFound
						}
					}
					return id, nil
				},
				Revalidate: func(context.Context, source.Request, source.Permit) error {
					validates++
					if validates > 1 && mode == "revoked" {
						return source.ErrDenied
					}
					return nil
				},
				HTTP: backend(
					func(context.Context, source.Request, source.Permit) (source.Result, error) {
						if mode == "error" {
							return stream(b), errors.New("secret")
						}
						if mode == "canceled" {
							cancel()
						}
						return stream(b), nil
					},
				),
			}
			result, err := s.Read(ctx, request(t, ""))
			if mode == "returned" {
				if err != nil {
					t.Fatal(err)
				}
				cancel()
				select {
				case <-b.closed:
				case <-time.After(time.Second):
					t.Fatal("cancellation did not close stream")
				}
				result.Stream.Body.Close()
				result.Stream.Body.Close()
			} else if err == nil {
				t.Fatal("late failure accepted")
			}
			if b.closes.Load() != 1 {
				t.Fatalf("close count %d", b.closes.Load())
			}
		})
	}
	b := &body{Reader: strings.NewReader("bytes")}
	s := source.Service{
		Resolve: identity,
		HTTP: backend(
			func(context.Context, source.Request, source.Permit) (source.Result, error) { return stream(b), nil },
		),
	}
	result, err := s.Read(t.Context(), request(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	bytes, err := io.ReadAll(result.Stream.Body)
	if err != nil || string(bytes) != "bytes" {
		t.Fatalf("%q %v", bytes, err)
	}
	result.Stream.Body.Close()
	if b.closes.Load() != 1 {
		t.Fatal("unclosed")
	}
}

type seekBody struct {
	*strings.Reader
	closed bool
}

func (b *seekBody) Close() error { b.closed = true; return nil }
func TestUnitValidatedStreamRemainsSeekable(t *testing.T) {
	b := &seekBody{Reader: strings.NewReader("0123456789")}
	s := source.Service{
		Resolve: identity,
		HTTP: backend(
			func(context.Context, source.Request, source.Permit) (source.Result, error) { return stream(b), nil },
		),
	}
	result, err := s.Read(t.Context(), request(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	seeker, ok := result.Stream.Body.(io.ReadSeeker)
	if !ok {
		t.Fatal("lost seek capability")
	}
	if pos, err := seeker.Seek(4, io.SeekStart); err != nil || pos != 4 {
		t.Fatalf("seek %d %v", pos, err)
	}
	content, err := io.ReadAll(result.Stream.Body)
	if err != nil || string(content) != "456789" {
		t.Fatalf("%q %v", content, err)
	}
	if _, err := seeker.Seek(-1, io.SeekStart); err == nil {
		t.Fatal("invalid seek accepted")
	}
	result.Stream.Body.Close()
	if !b.closed {
		t.Fatal("lost body ownership")
	}
}

func TestUnitBackendRevalidationAndChecksumAuthority(t *testing.T) {
	q := request(t, "artifact:up/a.pkg:r")
	q.Resource.Path = "a.pkg.sha256"
	q.Resource.EscapedPath = q.Resource.Path
	q.Resource.ChecksumOnly = true
	b := &body{Reader: strings.NewReader("sum")}
	service := source.Service{
		Resolve: identity,
		HTTP: backend(func(context.Context, source.Request, source.Permit) (source.Result, error) {
			return source.Result{
				Stream: &source.Stream{
					Body:           b,
					Status:         200,
					Representation: source.Representation{Size: 3},
				},
				Revalidate: func(context.Context) error { return source.ErrSuperseded },
			}, nil
		}),
	}
	if _, err := service.Read(
		t.Context(),
		q,
	); !errors.Is(err, source.ErrSuperseded) ||
		b.closes.Load() != 1 {
		t.Fatalf("fence %v closed%d", err, b.closes.Load())
	}
	for _, path := range []string{"a.pkg", "a.pkg.sha384", ".sha256", "dir/.sha1"} {
		q.Resource.Path = path
		q.Resource.EscapedPath = path
		if _, err := service.Read(t.Context(), q); !errors.Is(err, source.ErrInvalidRequest) {
			t.Fatalf("invalid checksum %q %v", path, err)
		}
	}
}

func TestUnitAdapterTargetNeverReplacesAuthorizationPath(t *testing.T) {
	q := request(t, "")
	pattern := "a.pkg"
	q.Repo.IncludesPattern = &pattern
	q.Resource.UpstreamPath = "private/origin.pkg"
	calls := 0
	s := &source.Service{
		Resolve: identity,
		HTTP: backend(
			func(_ context.Context, got source.Request, _ source.Permit) (source.Result, error) {
				calls++
				if got.Resource.Path != "a.pkg" ||
					got.Resource.UpstreamPath != "private/origin.pkg" {
					t.Fatal(got.Resource)
				}
				return itemResult(), nil
			},
		),
	}
	if _, err := s.Read(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	q.Resource.Path, q.Resource.EscapedPath = "denied.pkg", "denied.pkg"
	if _, err := s.Read(t.Context(), q); err == nil || calls != 1 {
		t.Fatal("target bypassed canonical policy", err, calls)
	}
	q.Resource.Path, q.Resource.EscapedPath = "a.pkg", "a.pkg"
	for _, invalid := range []string{"%zz", "/absolute", "a?secret", "../escape", "a%0ab"} {
		q.Resource.UpstreamPath = invalid
		if _, err := s.Read(t.Context(), q); !errors.Is(err, source.ErrInvalidRequest) {
			t.Fatal(invalid, err)
		}
	}
	q.Resource.UpstreamPath, q.Resource.ExternalURL = "valid", "https://up.example/file"
	if _, err := s.Read(t.Context(), q); !errors.Is(err, source.ErrInvalidRequest) {
		t.Fatal(err)
	}
	q.Resource.UpstreamPath, q.Resource.ExternalURL = "", ""
	q.Resource.Validate = func(context.Context, io.ReadSeeker, int64) error { return nil }
	if _, err := s.Read(t.Context(), q); !errors.Is(err, source.ErrInvalidRequest) {
		t.Fatal("validation needs schema variant", err)
	}
}

func TestUnitMetadataFolderPermissionAndDeliveryFence(t *testing.T) {
	q := request(t, "")
	include := "pkg/-/**"
	q.Repo.IncludesPattern = &include
	q.Resource.Kind, q.Resource.Path, q.Resource.EscapedPath = source.ResourceKindMetadata, "packument", "packument"
	q.Resource.PermissionFolder, q.Resource.PermissionPath = true, "pkg"
	var revoked bool
	svc := source.Service{
		Resolve: identity,
		Revalidate: func(context.Context, source.Request, source.Permit) error {
			if revoked {
				return source.ErrDenied
			}
			return nil
		},
		HTTP: backend(func(context.Context, source.Request, source.Permit) (source.Result, error) {
			return stream(io.NopCloser(strings.NewReader("{}"))), nil
		}),
	}
	result, err := svc.Read(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Stream.Body.Close()
	revoked = true
	if err = result.Revalidate(t.Context()); !errors.Is(err, source.ErrDenied) {
		t.Fatalf("delivery authorization: %v", err)
	}
	revoked = false
	q.Resource.Kind = source.ResourceKindArtifact
	if _, err = svc.Read(t.Context(), q); !errors.Is(err, source.ErrInvalidRequest) {
		t.Fatalf("artifact folder override: %v", err)
	}
	q.Resource.Kind = source.ResourceKindMetadata
	for _, path := range []string{"/pkg", "../pkg"} {
		q.Resource.PermissionPath = path
		if _, err = svc.Read(t.Context(), q); !errors.Is(err, source.ErrInvalidRequest) {
			t.Fatalf("invalid folder %s: %v", path, err)
		}
	}
	q.Resource.PermissionPath = "other"
	if _, err = svc.Read(t.Context(), q); err == nil {
		t.Fatal("repository exclusion accepted")
	}
}

func TestUnitMetadataDisclosuresRevalidateEachPath(t *testing.T) {
	for _, folder := range []string{"pkg", ""} {
		t.Run("folder="+folder, func(t *testing.T) {
			q := request(t, "")
			q.Resource = source.Resource{
				Kind:             source.ResourceKindMetadata,
				Path:             "metadata",
				Method:           "GET",
				PermissionFolder: true,
				PermissionPath:   folder,
			}
			revoked := false
			credentialRevoked := false
			svc := source.Service{
				Resolve: identity,
				Revalidate: func(_ context.Context, current source.Request, _ source.Permit) error {
					if revoked && current.Resource.Path == "pkg/-/pkg-1.0.0.tgz" {
						return source.ErrDenied
					}
					return nil
				},
				HTTP: backend(
					func(context.Context, source.Request, source.Permit) (source.Result, error) {
						out := stream(io.NopCloser(strings.NewReader("{}")))
						out.Revalidate = func(context.Context) error {
							if credentialRevoked {
								return source.ErrSuperseded
							}
							return nil
						}
						return out, nil
					},
				),
			}
			out, err := svc.Read(t.Context(), q)
			if err != nil {
				t.Fatal(err)
			}
			defer out.Stream.Body.Close()
			first, second := "pkg/-/pkg-1.0.0.tgz", "pkg/-/pkg-2.0.0.tgz"
			if err = out.CheckRead(t.Context(), first); err != nil {
				t.Fatal(err)
			}
			if err = out.CheckFolder(t.Context(), "pkg/-"); err != nil {
				t.Fatal("readable descendant folder denied", err)
			}
			revoked = true
			if err = out.Revalidate(t.Context()); err != nil {
				t.Fatal("folder no longer readable", err)
			}
			if err = out.CheckRead(t.Context(), first); !errors.Is(err, source.ErrDenied) {
				t.Fatal("revoked version disclosed", err)
			}
			if err = out.CheckRead(t.Context(), second); err != nil {
				t.Fatal("retained version denied", err)
			}
			if folder != "" {
				if err = out.CheckRead(
					t.Context(),
					"elsewhere/item",
				); !errors.Is(
					err,
					source.ErrDenied,
				) {
					t.Fatal("scope widened", err)
				}
			}
			if err = out.CheckRead(t.Context(), "pkg/../escape"); err == nil {
				t.Fatal("invalid path accepted")
			}
			if err = out.CheckFolder(t.Context(), "pkg/../escape"); err == nil {
				t.Fatal("invalid folder accepted")
			}
			if folder != "" &&
				!errors.Is(out.CheckFolder(t.Context(), "elsewhere"), source.ErrDenied) {
				t.Fatal("folder disclosure escaped original scope")
			}
			credentialRevoked = true
			if err = out.CheckRead(t.Context(), second); !errors.Is(err, source.ErrSuperseded) {
				t.Fatal("credential fence bypassed", err)
			}
			if !errors.Is(out.CheckFolder(t.Context(), "pkg/-"), source.ErrSuperseded) {
				t.Fatal("folder credential fence bypassed")
			}
		})
	}
}

func TestUnitMetadataMIMEAlternativesRequireExplicitValidatedContract(t *testing.T) {
	for _, change := range []func(*source.Resource){
		func(r *source.Resource) { r.Kind = source.ResourceKindArtifact },
		func(r *source.Resource) { r.Validate = nil },
		func(r *source.Resource) { r.ExpectedContentType = "text/html" },
		func(r *source.Resource) { r.ExpectedContentTypes = []string{"text/html", "text/html"} },
		func(r *source.Resource) { r.ExpectedContentTypes = []string{"text/*"} },
		func(r *source.Resource) { r.ExpectedContentTypes = []string{"Text/HTML"} },
		func(r *source.Resource) { r.ExpectedContentTypes = []string{"text/html; charset=utf-8"} },
		func(r *source.Resource) { r.ExpectedContentTypes = []string{"invalid"} },
	} {
		q := request(t, "")
		q.Resource.Kind = source.ResourceKindMetadata
		q.Resource.Variant = "validated"
		q.Resource.ExpectedContentTypes = []string{"text/html", "application/json"}
		q.Resource.Validate = func(context.Context, io.ReadSeeker, int64) error { return nil }
		change(&q.Resource)
		s := source.Service{
			Resolve: func(context.Context, repo.Config) (artmodel.SourceIdentity, error) {
				t.Fatal("invalid hint reached resolution")
				return artmodel.SourceIdentity{}, nil
			},
		}
		if _, err := s.Read(t.Context(), q); !errors.Is(err, source.ErrInvalidRequest) {
			t.Fatalf("invalid contract %v", err)
		}
	}
}

func TestUnitMetadataResponseValidatorRequiresExplicitContract(t *testing.T) {
	for _, change := range []func(*source.Resource){
		func(r *source.Resource) { r.Kind = source.ResourceKindArtifact },
		func(r *source.Resource) { r.Variant = "" },
		func(r *source.Resource) {
			r.Validate = func(context.Context, io.ReadSeeker, int64) error { return nil }
		},
	} {
		q := request(t, "")
		q.Resource.Kind = source.ResourceKindMetadata
		q.Resource.Variant = "response-base-v1"
		q.Resource.ValidateMetadata = func(context.Context, io.ReadSeeker, int64, source.MetadataResponse) error { return nil }
		change(&q.Resource)
		s := source.Service{
			Resolve: func(context.Context, repo.Config) (artmodel.SourceIdentity, error) {
				t.Fatal("invalid validator reached resolution")
				return artmodel.SourceIdentity{}, nil
			},
		}
		if _, err := s.Read(t.Context(), q); !errors.Is(err, source.ErrInvalidRequest) {
			t.Fatalf("invalid response contract: %v", err)
		}
	}
}

func TestUnitDestinationGuardRequiresExplicitAdapterContract(t *testing.T) {
	for _, missing := range []string{"url", "variant"} {
		q := request(t, "")
		q.Resource.ExternalURL = "https://example.invalid/file"
		q.Resource.Variant = "guard-v1"
		q.Resource.CheckURL = func(context.Context, *url.URL) error { return nil }
		if missing == "url" {
			q.Resource.ExternalURL = ""
		} else {
			q.Resource.Variant = ""
		}
		s := source.Service{
			Resolve: func(context.Context, repo.Config) (artmodel.SourceIdentity, error) {
				t.Fatal("invalid guard reached resolution")
				return artmodel.SourceIdentity{}, nil
			},
		}
		if _, err := s.Read(t.Context(), q); !errors.Is(err, source.ErrInvalidRequest) {
			t.Fatal("invalid guard accepted", err)
		}
	}
}

func TestUnitModuleLocationRequiresValidatedMetadataGET(t *testing.T) {
	for _, change := range []func(*source.Resource){
		func(r *source.Resource) { r.Kind = source.ResourceKindArtifact },
		func(r *source.Resource) { r.Kind = source.ResourceKindVersions },
		func(r *source.Resource) { r.Method = http.MethodHead },
		func(r *source.Resource) { r.ValidateMetadata = nil },
		func(r *source.Resource) { r.Variant = "" },
		func(r *source.Resource) { r.Checksums.SHA256 = strings.Repeat("a", 64) },
		func(r *source.Resource) { r.ExpectedContentType = "text/html" },
		func(r *source.Resource) { r.ExpectedContentTypes = []string{"application/json"} },
	} {
		q := request(t, "")
		q.Resource.Kind = source.ResourceKindMetadata
		q.Resource.ModuleDownloadLocation = true
		q.Resource.ExpectedContentType = "application/json"
		q.Resource.Variant = "module-location-v1"
		q.Resource.ValidateMetadata = func(context.Context, io.ReadSeeker, int64, source.MetadataResponse) error { return nil }
		change(&q.Resource)
		s := source.Service{
			Resolve: func(context.Context, repo.Config) (artmodel.SourceIdentity, error) {
				t.Fatal("invalid module location contract reached resolution")
				return artmodel.SourceIdentity{}, nil
			},
		}
		if _, err := s.Read(t.Context(), q); !errors.Is(err, source.ErrInvalidRequest) {
			t.Fatal(err)
		}
	}
}

func TestUnitNuGetEmptyFeedRequiresExplicitMetadataContract(t *testing.T) {
	for _, change := range []func(*source.Resource){
		func(r *source.Resource) { r.Kind = source.ResourceKindArtifact },
		func(r *source.Resource) { r.Kind = source.ResourceKindVersions },
		func(r *source.Resource) { r.Method = "HEAD" },
		func(r *source.Resource) { r.Variant = "" },
		func(r *source.Resource) { r.ValidateMetadata = nil },
		func(r *source.Resource) { r.ExpectedContentType = "application/json" },
		func(r *source.Resource) { r.Checksums.SHA256 = strings.Repeat("a", 64) },
	} {
		q := request(t, "")
		q.Resource = source.Resource{
			Path:                "feed",
			Kind:                source.ResourceKindMetadata,
			Method:              "GET",
			NuGetEmptyFeed:      true,
			Variant:             "atom-v1",
			ExpectedContentType: "application/atom+xml",
			ValidateMetadata:    func(context.Context, io.ReadSeeker, int64, source.MetadataResponse) error { return nil },
		}
		change(&q.Resource)
		svc := source.Service{
			Resolve: func(context.Context, repo.Config) (artmodel.SourceIdentity, error) {
				t.Fatal("invalid projection reached source")
				return artmodel.SourceIdentity{}, nil
			},
		}
		if _, err := svc.Read(t.Context(), q); !errors.Is(err, source.ErrInvalidRequest) {
			t.Fatal("invalid projection contract", err)
		}
	}
}

func TestUnitGalleryPOSTRequiresBoundedValidatedBodyAndHashedCacheIdentity(t *testing.T) {
	valid := func(t *testing.T) source.Request {
		t.Helper()
		q := request(t, "")
		q.Repo.PackageType = repo.AIEditorExtensions
		body := []byte(`{"filters":[]}`)
		sum := sha256.Sum256(body)
		q.Resource = source.Resource{
			Kind:                source.ResourceKindMetadata,
			Path:                fmt.Sprintf("gallery/queries/%x.json", sum),
			UpstreamPath:        "extensionquery",
			Method:              http.MethodPost,
			PostBody:            body,
			PermissionFolder:    true,
			Variant:             "aieditorextensions-gallery-v1",
			Accept:              "application/json;api-version=3.0-preview.1",
			ExpectedContentType: "application/json",
			ValidateMetadata: func(context.Context, io.ReadSeeker, int64, source.MetadataResponse) error {
				return nil
			},
		}
		return q
	}
	called := false
	svc := source.Service{
		Resolve: identity,
		HTTP: backend(
			func(_ context.Context, q source.Request, _ source.Permit) (source.Result, error) {
				called = true
				if q.Resource.Method != http.MethodPost ||
					string(q.Resource.PostBody) != `{"filters":[]}` {
					t.Fatal("gallery POST body changed before backend")
				}
				return stream(io.NopCloser(strings.NewReader(`{}`))), nil
			},
		),
	}
	result, err := svc.Read(t.Context(), valid(t))
	if err != nil || !called {
		t.Fatalf("valid gallery POST rejected: %v, backend called %t", err, called)
	}
	defer result.Stream.Body.Close()
	for _, tc := range []struct {
		name   string
		change func(*source.Request)
	}{
		{"other format", func(q *source.Request) { q.Repo.PackageType = repo.NPM }},
		{"empty body", func(q *source.Request) { q.Resource.PostBody = nil }},
		{"non-json body", func(q *source.Request) { q.Resource.PostBody = []byte("bad") }},
		{"unhashed body", func(q *source.Request) { q.Resource.PostBody = []byte(`{"filters":[1]}`) }},
		{"large body", func(q *source.Request) {
			q.Resource.PostBody = append([]byte(`{"x":"`), append([]byte(strings.Repeat("a", 64<<10)), []byte(`"}`)...)...)
		}},
		{"other upstream path", func(q *source.Request) { q.Resource.UpstreamPath = "admin/secret" }},
		{"external url", func(q *source.Request) { q.Resource.ExternalURL = "https://example.org/" }},
		{"query", func(q *source.Request) { q.Resource.Query = "token=secret" }},
		{"checksum-only", func(q *source.Request) { q.Resource.ChecksumOnly = true }},
		{"mutable", func(q *source.Request) { q.Resource.Mutable = true }},
		{"gone fallback", func(q *source.Request) { q.Resource.GoneIsMissing = true }},
		{"smart peer", func(q *source.Request) { q.Resource.RequireSmart = true }},
		{"smart aql", func(q *source.Request) { q.Resource.SmartAQL = "items.find({})" }},
		{"module projection", func(q *source.Request) { q.Resource.ModuleDownloadLocation = true }},
		{"empty feed projection", func(q *source.Request) { q.Resource.NuGetEmptyFeed = true }},
		{"wrong mime", func(q *source.Request) { q.Resource.ExpectedContentType = "text/plain" }},
		{"no validator", func(q *source.Request) { q.Resource.ValidateMetadata = nil }},
		{"read body on get", func(q *source.Request) { q.Resource.Method = http.MethodGet }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := valid(t)
			tc.change(&q)
			_, err := svc.Read(t.Context(), q)
			if !errors.Is(err, source.ErrInvalidRequest) {
				t.Fatalf("invalid gallery POST admitted: %v", err)
			}
		})
	}
}

func TestUnitAuthorityDoesNotReadBackendAndRechecksDescendants(t *testing.T) {
	q := request(t, "")
	q.Resource = source.Resource{Kind: source.ResourceKindMetadata, Path: "pkg/index.json", PermissionFolder: true, PermissionPath: "pkg", Method: http.MethodGet}
	calls, checks := 0, 0
	generation := "revision-1"
	s := &source.Service{Resolve: func(ctx context.Context, c repo.Config) (artmodel.SourceIdentity, error) {
		id, err := identity(ctx, c)
		id.Generation = artmodel.SourceGeneration(generation)
		return id, err
	}, Revalidate: func(context.Context, source.Request, source.Permit) error { checks++; return nil }, HTTP: backend(func(context.Context, source.Request, source.Permit) (source.Result, error) {
		calls++
		return itemResult(), nil
	})}
	authority, err := s.Authorize(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	if err := authority.CheckPermission(t.Context(), "pkg/descendant.tgz"); err != nil {
		t.Fatal(err)
	}
	if err := authority.CheckRead(t.Context(), "outside/secret.tgz"); !errors.Is(err, source.ErrDenied) {
		t.Fatal(err)
	}
	if err := authority.CheckFolder(t.Context(), "pkg/nested"); err != nil {
		t.Fatal("authorized descendant folder", err)
	}
	if err := authority.CheckFolder(t.Context(), "outside"); !errors.Is(err, source.ErrDenied) {
		t.Fatal("folder escaped authority scope", err)
	}
	if calls != 0 || checks < 2 {
		t.Fatal(calls, checks)
	}
	generation = "changed"
	if err := authority.Revalidate(t.Context()); !errors.Is(err, source.ErrSuperseded) {
		t.Fatal(err)
	}
	if err := authority.CheckFolder(t.Context(), "pkg/nested"); !errors.Is(err, source.ErrSuperseded) {
		t.Fatal("folder reused superseded authority", err)
	}
}

func TestUnitRefreshMetadataIsTrustedAndPreservesCacheOnly(t *testing.T) {
	q := request(t, "")
	q.Resource.RefreshMetadata = true
	s := &source.Service{Resolve: identity}
	if _, err := s.Authorize(t.Context(), q); !errors.Is(err, source.ErrInvalidRequest) {
		t.Fatal(err)
	}
	q.Resource.Kind = source.ResourceKindMetadata
	q.CacheOnly = true
	reads := 0
	s.Cache = backend(func(_ context.Context, _ source.Request, permit source.Permit) (source.Result, error) {
		reads++
		if permit.UpstreamNetworkAllowed || permit.Intent != source.RetrievalIntentCacheOnly {
			t.Fatal(permit)
		}
		return itemResult(), nil
	})
	if _, err := s.Read(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	if reads != 1 {
		t.Fatal(reads)
	}
}

func TestUnitContentOpenMarkerPreservesErrorIdentity(t *testing.T) {
	for _, cause := range []error{fmt.Errorf("cached file: %w", format.ErrStorageFault), source.ErrUnavailable, context.DeadlineExceeded, &source.HTTPError{Status: 503, RetryAfter: time.Second}} {
		marked := &source.ContentOpenError{Err: cause}
		if marked.Error() != cause.Error() || !errors.Is(marked, cause) {
			t.Fatal("content marker lost cause", marked, cause)
		}
	}
}

func TestUnitTrustedLookupFaultSurvivesSourceBoundaries(t *testing.T) {
	for _, stage := range []string{"source identity", "backend lookup", "current authority", "backend fence", "final source", "late source", "late current", "authority delivery"} {
		t.Run(stage, func(t *testing.T) {
			cause := errors.New("database statement dropped")
			fault := fmt.Errorf("own lookup: %w: %w", kernel.ErrStore, cause)
			q := request(t, "")
			content := &body{Reader: strings.NewReader("content")}
			resolves, reads := 0, 0
			late := false
			svc := source.Service{
				Resolve: func(ctx context.Context, c repo.Config) (artmodel.SourceIdentity, error) {
					resolves++
					if stage == "source identity" || stage == "final source" && resolves > 1 || stage == "late source" && late || stage == "authority delivery" && late {
						return artmodel.SourceIdentity{}, fault
					}
					return identity(ctx, c)
				},
				Revalidate: func(context.Context, source.Request, source.Permit) error {
					if stage == "current authority" || stage == "late current" && late {
						return fault
					}
					return nil
				},
				HTTP: backend(func(context.Context, source.Request, source.Permit) (source.Result, error) {
					reads++
					if stage == "backend lookup" {
						return source.Result{}, fault
					}
					out := stream(content)
					if stage == "backend fence" {
						out.Revalidate = func(context.Context) error { return fault }
					}
					return out, nil
				}),
			}
			var err error
			if stage == "authority delivery" {
				authority, initial := svc.Authorize(t.Context(), q)
				if initial != nil {
					t.Fatal(initial)
				}
				late = true
				err = authority.Revalidate(t.Context())
			} else {
				out, initial := svc.Read(t.Context(), q)
				err = initial
				if stage == "late source" || stage == "late current" {
					if initial != nil {
						t.Fatal(initial)
					}
					late = true
					err = out.Revalidate(t.Context())
				}
				if out.Stream != nil {
					_ = out.Stream.Body.Close()
				}
			}
			if err != fault || !errors.Is(err, kernel.ErrStore) || !errors.Is(err, cause) {
				t.Fatalf("lost trusted lookup identity: %v", err)
			}
			wantClosed := int32(0)
			if reads > 0 && stage != "backend lookup" {
				wantClosed = 1
			}
			if content.closes.Load() != wantClosed {
				t.Fatal("source body ownership", content.closes.Load(), wantClosed)
			}
		})
	}
}

func TestUnitUnmarkedSourceFailuresKeepTheirVerdicts(t *testing.T) {
	for _, tc := range []struct {
		name          string
		failure, want error
	}{
		{"missing", fmt.Errorf("missing: %w", kernel.ErrNotFound), kernel.ErrNotFound},
		{"conflict", fmt.Errorf("conflict: %w", kernel.ErrConflict), source.ErrUnavailable},
		{"cancelled", fmt.Errorf("query ended: %w", context.Canceled), context.Canceled},
		{"deadline", fmt.Errorf("query ended: %w", context.DeadlineExceeded), context.DeadlineExceeded},
		{"unmarked upstream", errors.New("upstream connection failed"), source.ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := source.Service{Resolve: identity, HTTP: backend(func(context.Context, source.Request, source.Permit) (source.Result, error) {
				return source.Result{}, tc.failure
			})}
			_, err := svc.Read(t.Context(), request(t, ""))
			if !errors.Is(err, tc.want) || errors.Is(err, kernel.ErrStore) {
				t.Fatalf("changed ordinary verdict %v", err)
			}
		})
	}
}

func TestUnitEndedSourceReadDoesNotResolveAStore(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		t.Run(fmt.Sprint(deadline), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			if deadline {
				cancel()
				ctx, cancel = context.WithDeadline(t.Context(), time.Unix(1, 0))
			} else {
				cancel()
			}
			defer cancel()
			calls := 0
			svc := source.Service{Resolve: func(context.Context, repo.Config) (artmodel.SourceIdentity, error) {
				calls++
				return artmodel.SourceIdentity{}, kernel.ErrStore
			}}
			_, err := svc.Read(ctx, request(t, ""))
			if !errors.Is(err, ctx.Err()) || errors.Is(err, kernel.ErrStore) || calls != 0 {
				t.Fatal("ended request reached store", err, calls)
			}
		})
	}
}

func TestUnitContentReadFailureStaysOnTheOwnedBody(t *testing.T) {
	for _, failure := range []error{io.ErrUnexpectedEOF, context.DeadlineExceeded, fmt.Errorf("content read: %w", kernel.ErrStore)} {
		t.Run(failure.Error(), func(t *testing.T) {
			content := &body{Reader: iotest.ErrReader(failure)}
			svc := source.Service{Resolve: identity, HTTP: backend(func(context.Context, source.Request, source.Permit) (source.Result, error) {
				return stream(content), nil
			})}
			out, err := svc.Read(t.Context(), request(t, ""))
			if err != nil {
				t.Fatal("content was classified before a read", err)
			}
			_, err = io.ReadAll(out.Stream.Body)
			if err != failure {
				t.Fatal("content read lost its phase/cause", err)
			}
			if err := out.Stream.Body.Close(); err != nil {
				t.Fatal(err)
			}
			if content.closes.Load() != 1 {
				t.Fatal("content body not closed", content.closes.Load())
			}
		})
	}
}

// TestUnitEvidencePathsReadTheCacheAlone: a read below the evidence folder
// of a remote repository is a read of its cache, whatever the entry point
// asked for: the upstream is never the backend, and the permit allows no
// network. Every other path is read as before (P23 LIFE-01b, #2783).
func TestUnitEvidencePathsReadTheCacheAlone(t *testing.T) {
	upstream, cache := 0, 0
	missing := false
	s := &source.Service{
		Resolve: identity,
		HTTP: backend(func(_ context.Context, q source.Request, _ source.Permit) (source.Result, error) {
			upstream++
			return source.Result{Item: &artmodel.Item{RepoKey: "up", Name: q.Resource.Path, Cached: true}}, nil
		}),
		Cache: backend(func(_ context.Context, q source.Request, p source.Permit) (source.Result, error) {
			cache++
			if !q.CacheOnly || p.Intent != source.RetrievalIntentCacheOnly || p.UpstreamNetworkAllowed {
				t.Errorf("the cache was asked with %+v and the permit %+v", q, p)
			}
			if missing {
				return source.Result{}, kernel.ErrNotFound
			}
			return source.Result{Item: &artmodel.Item{RepoKey: "up", Name: q.Resource.Path, Cached: true}}, nil
		}),
	}
	for _, p := range []string{".evidence/aa/bb/doc.json", ".evidence/doc.json"} {
		q := request(t, "")
		q.Resource.Path, q.Resource.EscapedPath = p, p
		upstream, cache = 0, 0
		got, err := s.Read(t.Context(), q)
		if err != nil || got.Item == nil || upstream != 0 || cache != 1 {
			t.Errorf("a read of %s: %+v, %v, with %d upstream and %d cache reads", p, got, err, upstream, cache)
		}
		if _, err := s.Authorize(t.Context(), q); err != nil || upstream != 0 {
			t.Errorf("an authorisation of %s: %v, with %d upstream reads", p, err, upstream)
		}
		missing = true
		if _, err := s.Read(t.Context(), q); !errors.Is(err, kernel.ErrNotFound) || upstream != 0 {
			t.Errorf("a read of %s the cache does not hold: %v, with %d upstream reads", p, err, upstream)
		}
		missing = false
	}
	for _, p := range []string{"a.pkg", "libs/.evidence/doc.json", ".Evidence/doc.json"} {
		q := request(t, "")
		q.Resource.Path, q.Resource.EscapedPath = p, p
		upstream, cache = 0, 0
		if _, err := s.Read(t.Context(), q); err != nil || upstream != 1 || cache != 0 {
			t.Errorf("a read of %s: %v, with %d upstream and %d cache reads", p, err, upstream, cache)
		}
	}
}
