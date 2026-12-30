package service_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	evinmem "github.com/weaveplatform/artifactweave/internal/evidence/adapters/inmem"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/reader"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/verify"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

var (
	errBoom = errors.New("boom")
	clock   = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
)

const (
	subjectPath = "org/app.jar"
	slsa        = "https://slsa.dev/provenance/v1"
)

func sha(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// files is the artifacts module's evidence files, in memory. Its writes do
// not roll back with a transaction: the tests of that are over the real
// stores in test/server/evidence.
type files struct {
	// subjects are the files of the local and federated repositories, by
	// "<repository>/<path>"; located are what a virtual repository's path
	// resolves to; invalid are folders and files only a remote cache holds.
	subjects map[string]artifactsapi.EvidenceSubject
	located  map[string]artifactsapi.EvidenceSubject
	invalid  map[string]bool
	stored   map[string]artifactsapi.EvidenceFile
	puts     []string
	// fail fails the named call with its error.
	fail map[string]error
	// beforeLock runs before LockSubject reads, as an overwrite that lands
	// between a create's first read and its transaction does.
	beforeLock func()
	// onLock runs there too, inside the create's transaction, which the
	// in-memory store lets no other context into.
	onLock func(context.Context)
	// beforeEntity runs before PutEntity looks, inside the transaction.
	beforeEntity func()
}

func newFiles() *files {
	return &files{
		subjects: map[string]artifactsapi.EvidenceSubject{}, located: map[string]artifactsapi.EvidenceSubject{},
		invalid: map[string]bool{}, stored: map[string]artifactsapi.EvidenceFile{}, fail: map[string]error{},
	}
}

func (f *files) find(call, repository, p string, virtual bool) (artifactsapi.EvidenceSubject, error) {
	key := repository + "/" + strings.Trim(p, "/")
	if err := f.fail[call]; err != nil {
		return artifactsapi.EvidenceSubject{}, err
	}
	if f.invalid[key] {
		return artifactsapi.EvidenceSubject{}, fmt.Errorf("%w: %s", kernel.ErrInvalid, key)
	}
	if s, ok := f.located[key]; ok && virtual {
		return s, nil
	}
	if s, ok := f.subjects[key]; ok {
		return s, nil
	}
	return artifactsapi.EvidenceSubject{}, fmt.Errorf("%s: %w", key, kernel.ErrNotFound)
}

func (f *files) Subject(_ context.Context, repository, p string) (artifactsapi.EvidenceSubject, error) {
	return f.find("subject", repository, p, false)
}

func (f *files) Locate(_ context.Context, repository, p string) (artifactsapi.EvidenceSubject, error) {
	return f.find("locate", repository, p, true)
}

func (f *files) LockSubject(ctx context.Context, repository, p string) (artifactsapi.EvidenceSubject, error) {
	if f.beforeLock != nil {
		f.beforeLock()
	}
	if f.onLock != nil {
		f.onLock(ctx)
	}
	return f.find("lock", repository, p, false)
}

// PutEntity stores the placeholder unless its path holds something, which is
// a conflict when it is anything but the id.
func (f *files) PutEntity(_ context.Context, repository, entityType, id string) (artifactsapi.EvidenceSubject, error) {
	if f.beforeEntity != nil {
		f.beforeEntity()
	}
	if err := f.fail["entity"]; err != nil {
		return artifactsapi.EvidenceSubject{}, err
	}
	p := artifactsapi.EntityPlaceholder(entityType, id)
	key := repository + "/" + p
	if held, ok := f.subjects[key]; ok && held.SHA256 != sha(id) || f.invalid[key] {
		return artifactsapi.EvidenceSubject{}, fmt.Errorf("%s: %w", key, kernel.ErrConflict)
	}
	f.subjects[key] = artifactsapi.EvidenceSubject{Repository: repository, Class: repo.Local, Path: p, SHA256: sha(id), Size: int64(len(id))}
	return f.subjects[key], nil
}

func (f *files) Put(_ context.Context, file artifactsapi.EvidenceFile) error {
	call := "put"
	if strings.Contains(file.Path, "/attachments/") {
		call = "put attachment"
	}
	if err := f.fail[call]; err != nil {
		return err
	}
	key := file.Repository + "/" + file.Path
	if _, ok := f.stored[key]; ok {
		return fmt.Errorf("%s: %w", key, kernel.ErrConflict)
	}
	f.stored[key] = file
	f.puts = append(f.puts, key)
	return nil
}

func (f *files) Open(_ context.Context, repository, p string) (io.ReadCloser, error) {
	if err := f.fail["open"]; err != nil {
		return nil, err
	}
	file, ok := f.stored[repository+"/"+p]
	if !ok {
		return nil, fmt.Errorf("%s/%s: %w", repository, p, kernel.ErrNotFound)
	}
	return io.NopCloser(bytes.NewReader(file.Content)), nil
}

func (f *files) CurrentDigests(_ context.Context, repository string, paths []string) (map[string]string, error) {
	if err := f.fail["digests"]; err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, p := range paths {
		if s, ok := f.subjects[repository+"/"+p]; ok {
			out[p] = s.SHA256
		}
	}
	return out, nil
}

// SetProperties changes the stored file's properties as the port says: a
// value replaces the property, and an empty list removes it.
func (f *files) SetProperties(_ context.Context, repository, p string, set map[string][]string) error {
	if err := f.fail["properties"]; err != nil {
		return err
	}
	key := repository + "/" + p
	file, ok := f.stored[key]
	if !ok {
		return fmt.Errorf("%s: %w", key, kernel.ErrNotFound)
	}
	props := map[string][]string{}
	maps.Copy(props, file.Properties)
	for name, values := range set {
		if len(values) == 0 {
			delete(props, name)
			continue
		}
		props[name] = values
	}
	file.Properties = props
	f.stored[key] = file
	return nil
}

// File returns the stored file as the port does, without its content.
func (f *files) File(_ context.Context, repository, p string) (artifactsapi.EvidenceFile, error) {
	file, ok := f.stored[repository+"/"+p]
	if !ok {
		return artifactsapi.EvidenceFile{}, fmt.Errorf("%s/%s: %w", repository, p, kernel.ErrNotFound)
	}
	file.Content = nil
	return file, nil
}

func (*files) Delete(context.Context, string, string) error { return nil }

func (*files) DeleteFolder(context.Context, string, string) error { return nil }

// repositories are the repositories by key.
type repositories struct {
	configs map[string]repo.Config
	fail    map[string]error
}

func (r *repositories) Get(_ context.Context, key string) (repo.Config, error) {
	if err := r.fail[key]; err != nil {
		return repo.Config{}, err
	}
	c, ok := r.configs[key]
	if !ok {
		return repo.Config{}, fmt.Errorf("repository %s: %w", key, kernel.ErrNotFound)
	}
	return c, nil
}

func (r *repositories) ProjectRepository(ctx context.Context, key string) (artifactsapi.ProjectRepository, error) {
	c, err := r.Get(ctx, key)
	return artifactsapi.ProjectRepository{Key: c.Key, Class: c.Class}, err
}

// keys is the trusted keys by alias.
type keys map[string]crypto.PublicKey

func (k keys) ByAlias(_ context.Context, alias string) (accessapi.TrustedKey, crypto.PublicKey, error) {
	if alias == "broken" {
		return accessapi.TrustedKey{}, nil, errBoom
	}
	pub, ok := k[alias]
	if !ok {
		return accessapi.TrustedKey{}, nil, kernel.ErrNotFound
	}
	return accessapi.TrustedKey{Alias: alias, Fingerprint: "fp-" + alias}, pub, nil
}

// grant is what a caller holds on the paths below a prefix of a repository,
// in one section.
type grant struct {
	resource accessapi.ResourceType
	repo     string
	prefix   string
	actions  accessapi.Actions
}

func decider(grants ...grant) *accessapitest.Decider {
	return &accessapitest.Decider{
		AllowsFunc: func(rt accessapi.ResourceType, target accessapi.Repo, path string, want accessapi.Actions) bool {
			for _, g := range grants {
				if g.resource == rt && g.repo == target.Key && strings.HasPrefix(path, g.prefix) && want&^g.actions == 0 {
					return true
				}
			}
			return false
		},
	}
}

const (
	read   = accessapi.ActionRead
	create = accessapi.ActionRead | accessapi.ActionAnnotate
	revoke = accessapi.ActionRead | accessapi.ActionDelete
)

type world struct {
	t     *testing.T
	st    *evinmem.Store
	files *files
	repos *repositories
	priv  ed25519.PrivateKey
	svc   *service.Service
	// current is what the caller holds inside the transaction; nil is what
	// the request's decider holds.
	current *accessapitest.Decider
}

// newWorld holds the local libs-local, the federated fed-local, the remote
// up, the build-info repository and the virtual virt, with org/app.jar in
// libs-local, reached through virt too.
func newWorld(t *testing.T) *world {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, st: evinmem.New(memtx.New()), files: newFiles(), priv: priv}
	w.repos = &repositories{fail: map[string]error{}, configs: map[string]repo.Config{
		"libs-local":             {Key: "libs-local", Class: repo.Local, PackageType: repo.Generic},
		"fed-local":              {Key: "fed-local", Class: repo.Federated, PackageType: repo.Generic},
		"up":                     {Key: "up", Class: repo.Remote, PackageType: repo.Generic},
		"virt":                   {Key: "virt", Class: repo.Virtual, PackageType: repo.Generic},
		"artifactory-build-info": {Key: "artifactory-build-info", Class: repo.Local, PackageType: repo.BuildInfo},
	}}
	w.file("libs-local", subjectPath, "content")
	w.files.located["virt/"+subjectPath] = w.files.subjects["libs-local/"+subjectPath]
	auth := authority.Authority{
		Authenticator: &accessapitest.Authenticator{},
		Authorizer: &accessapitest.Authorizer{DecideFunc: func(ctx context.Context, _ accessapi.Subject, _ bool) (accessapi.Decider, error) {
			if w.current != nil {
				return w.current, nil
			}
			d, _ := accessapi.DeciderFrom(ctx)
			return d, nil
		}},
		Projects: &accessapitest.Projects{},
	}
	w.svc = &service.Service{
		Store: w.st, Files: w.files, Repositories: w.repos, Authority: auth,
		Judge:  verify.Judge{Keys: keys{"signer": pub}},
		Reader: reader.Reader{Store: w.st, Repositories: w.repos, Authority: auth, Files: w.files},
		Now:    func() time.Time { return clock },
	}
	return w
}

// file puts a file with content at p of repository.
func (w *world) file(repository, p, content string) artifactsapi.EvidenceSubject {
	s := artifactsapi.EvidenceSubject{
		Repository: repository, Class: w.repos.configs[repository].Class, Path: p,
		SHA256: sha(content), Size: int64(len(content)),
	}
	w.files.subjects[repository+"/"+p] = s
	return s
}

// as is the request context of a caller with the grants.
func as(name string, grants ...grant) context.Context {
	return accessapi.WithCaller(context.Background(), kernel.Principal{Name: name}, decider(grants...))
}

// alice may create evidence anywhere in libs-local.
func alice() context.Context {
	return as("alice", grant{accessapi.ResourceArtifact, "libs-local", "", create})
}

// statement is an in-toto statement about content with the digest, with
// extra members appended.
func statement(digest, extra string) []byte {
	return []byte(`{"_type":"https://in-toto.io/Statement/v1","subject":[{"name":"app.jar","digest":{"sha256":"` +
		digest + `"}}],"predicateType":"` + slsa + `","predicate":{"builder":"ci"}` + extra + `}`)
}

// envelope is a DSSE envelope of payload signed by the world's key under
// keyID, with extra top-level members appended.
func (w *world) envelope(payload []byte, keyID, extra string) []byte {
	sig := ed25519.Sign(w.priv, attest.PAE(attest.PayloadType, payload))
	return []byte(`{"payload":"` + base64.StdEncoding.EncodeToString(payload) +
		`","payloadType":"application/vnd.in-toto+json","signatures":[{"keyid":"` + keyID +
		`","sig":"` + base64.StdEncoding.EncodeToString(sig) + `"}]` + extra + `}`)
}

// signed is a verifying envelope about org/app.jar's content.
func (w *world) signed() []byte { return w.envelope(statement(sha("content"), ""), "signer", "") }

func (w *world) create(ctx context.Context, repository, p string, body []byte) (evidenceapi.Evidence, error) {
	return w.svc.Create(ctx, service.CreateRequest{Repository: repository, Path: p, ProviderID: "ci", Body: body})
}

func (w *world) records() []evidenceapi.Evidence {
	w.t.Helper()
	out, _, err := w.st.EvidenceRecords().Search(context.Background(), evidenceapi.Query{IncludeRevoked: true}, kernel.Page{})
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

// wantRefusal fails unless err is an API error of the status whose message
// holds text.
func wantRefusal(t *testing.T, name string, err error, status int, text string) {
	t.Helper()
	var typed *apierror.Error
	if !errors.As(err, &typed) || typed.Status != status || !strings.Contains(typed.Message, text) {
		t.Errorf("%s: %v, want %d with %q", name, err, status, text)
	}
}
