package npm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pkgindex"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// AttestationSuffix is the name npm publish gives a provenance bundle's
// attachment in place of the tarball's .tgz.
const AttestationSuffix = ".sigstore"

// MaxAttestationSize bounds one provenance bundle, on a publish and when the
// index reads a stored one, which a REST deploy may make any size. The
// bundles npm makes are around 10 KB (ruling R18 of #2754).
const MaxAttestationSize = 1 << 20

// What a bundle lacks, or how it differs from the version it is published
// with, worded to follow "does not attest name@version: ".
var (
	errNoBundle     = errors.New("it is not a JSON object with a DSSE envelope")
	errUnsigned     = errors.New("it has no signed DSSE envelope")
	errNoStatement  = errors.New("its envelope holds no in-toto statement")
	errNotOne       = errors.New("not one")
	errOtherSubject = errors.New("its subject is")
	errOtherTarball = errors.New("its subject's SHA-512 is not the tarball's")
)

// Attestation is a Sigstore bundle that attests one version, as npm publish
// --provenance makes it. Only its shape and its subject are read: the
// signature and the signer are npm audit signatures' to judge, against
// Sigstore's own keys, and nothing here vouches for them.
type Attestation struct {
	// PredicateType is the statement's, which dist.attestations.provenance
	// names.
	PredicateType string
	// Bundle is the bundle's JSON as it was sent.
	Bundle json.RawMessage
	// subject and sha512 are the statement's one subject.
	subject, sha512 string
}

// AttestationPath is where the bundle of name at version is stored: beside
// its tarball, so that both share the version's folder and permissions.
func AttestationPath(name, version string) string {
	return bundlePath(CanonicalPath(name, version))
}

// bundlePath is the path of the bundle beside the tarball at p.
func bundlePath(p string) string { return strings.TrimSuffix(p, ".tgz") + AttestationSuffix }

// attested is the path of the tarball that a bundle at p would attest; ok is
// false for a path no indexed tarball's bundle has.
func attested(p string) (tarball string, ok bool) {
	stem, ok := strings.CutSuffix(p, AttestationSuffix)
	if !ok || !candidate(stem+".tgz") {
		return "", false
	}
	return stem + ".tgz", true
}

// Sidecars names the provenance bundle beside a tarball, which the item
// service deletes, copies, moves and restores with it. Every .tgz owns one,
// not only one at a canonical path: strict layout keeps a stray tarball
// until a conversion moves it, and a bundle left behind by that move, or by
// a move out and back, would leave the version without its attestation.
func (Handler) Sidecars(_ repo.Config, p string) []string {
	if !strings.HasSuffix(p, ".tgz") {
		return nil
	}
	return []string{bundlePath(p)}
}

// ParseAttestation reads b as a bundle: a JSON object with a signed DSSE
// envelope whose payload is an in-toto statement about one subject. Its
// error says what b lacks.
func ParseAttestation(b []byte) (*Attestation, error) {
	var bundle struct {
		Envelope *struct {
			Payload    []byte `json:"payload"`
			Signatures []struct {
				Sig string `json:"sig"`
			} `json:"signatures"`
		} `json:"dsseEnvelope"` //nolint:tagliatelle // Sigstore's name
	}
	if err := json.Unmarshal(b, &bundle); err != nil {
		return nil, errNoBundle
	}
	e := bundle.Envelope
	if e == nil || len(e.Payload) == 0 || len(e.Signatures) == 0 || e.Signatures[0].Sig == "" {
		return nil, errUnsigned
	}
	var statement struct {
		PredicateType string `json:"predicateType"` //nolint:tagliatelle // in-toto's name
		Subject       []struct {
			Name   string `json:"name"`
			Digest struct {
				SHA512 string `json:"sha512"`
			} `json:"digest"`
		} `json:"subject"`
	}
	if json.Unmarshal(e.Payload, &statement) != nil || statement.PredicateType == "" {
		return nil, errNoStatement
	}
	if n := len(statement.Subject); n != 1 {
		return nil, fmt.Errorf("its statement has %d subjects, %w", n, errNotOne)
	}
	s := statement.Subject[0]
	return &Attestation{
		PredicateType: statement.PredicateType, Bundle: b,
		subject: s.Name, sha512: s.Digest.SHA512,
	}, nil
}

// Attests returns nil when a's subject is name at version with the tarball
// whose SHA-512 is sha512, in hex, and otherwise an error saying how it
// differs. It is npm's own check of a --provenance-file.
func (a *Attestation) Attests(name, version, sha512 string) error {
	if want := packageURL(name, version); a.subject != want {
		return fmt.Errorf("%w %q, not %s", errOtherSubject, a.subject, want)
	}
	if sha512 == "" || !strings.EqualFold(a.sha512, sha512) {
		return errOtherTarball
	}
	return nil
}

// packageURL names a version as npm's statements do, with a scope's @
// escaped and its slash kept.
func packageURL(name, version string) string {
	if scoped, ok := strings.CutPrefix(name, "@"); ok {
		name = "%40" + scoped
	}
	return "pkg:npm/" + name + "@" + version
}

// readAttestation reads the stored content of size bytes under sha as a
// bundle, nil when it is none. A bundle can also arrive by a REST deploy,
// whose content nothing checked.
func readAttestation(
	ctx context.Context, blobs format.Blobs, sha string, size int64,
) (*Attestation, error) {
	if size > MaxAttestationSize {
		return nil, nil //nolint:nilnil // content that is no bundle is no failure
	}
	rc, _, err := blobs.Open(ctx, sha)
	if err != nil {
		return nil, fmt.Errorf("npm: open %s: %w", sha, err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("npm: read %s: %w", sha, err)
	}
	a, err := ParseAttestation(b)
	if err != nil {
		return nil, nil //nolint:nilnil,nilerr // content that is no bundle is no failure
	}
	return a, nil
}

// StoredAttestation is the bundle stored beside it, the tarball of name at
// version, when it attests that tarball, and nil when there is none or it
// attests other content, as one left beside an overwritten tarball does.
func StoredAttestation(
	ctx context.Context, st format.Store, blobs format.Blobs, it model.Item, name, version string,
) (*Attestation, error) {
	p := bundlePath(it.FullPath())
	bundle, err := st.Items().Get(ctx, it.RepoKey, it.Cached, p)
	switch {
	case errors.Is(err, kernel.ErrNotFound) || err == nil && bundle.Folder:
		return nil, nil //nolint:nilnil // no bundle is no failure
	case err != nil:
		return nil, fmt.Errorf("npm: bundle %s: %w", p, err)
	}
	a, err := readAttestation(ctx, blobs, bundle.Actual.SHA256, bundle.Size)
	if err != nil || a == nil || a.Attests(name, version, it.Actual.SHA512) != nil {
		return nil, err
	}
	return a, nil
}

// predicateType is what the index records of a, the bundle beside it, for
// name at version: "" when a attests other content or there is none.
func predicateType(a *Attestation, it model.Item, name, version string) string {
	if a == nil || a.Attests(name, version, it.Actual.SHA512) != nil {
		return ""
	}
	return a.PredicateType
}

// settleAttestation brings the version whose tarball is at p in line with a,
// the bundle now beside it, or nil when that was removed. A bundle may
// arrive before its tarball, as a federated mirror may apply it: then there
// is no version yet, and indexing the tarball reads the bundle.
func settleAttestation(
	ctx context.Context, st format.Store, c repo.Config, p string, a *Attestation,
) error {
	it, err := st.Items().Get(ctx, c.Key, pkgindex.Stored(c).Cached, p)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("npm: tarball %s: %w", p, err)
	}
	pv, ok, err := versionOf(ctx, st, it.ID)
	if err != nil || !ok {
		return err
	}
	m, err := DecodeMetadata(pv.Metadata)
	if err != nil {
		return err
	}
	// An indexed tarball is at its canonical path, which names its package.
	name, _, _ := canonicalParts(p)
	predicate := predicateType(a, it, name, pv.Version)
	if predicate == m.Dist.Attestation {
		return nil
	}
	m.Dist.Attestation = predicate
	pv.Metadata = m.encode()
	if _, err := st.Packages().PutVersion(ctx, pv); err != nil {
		return fmt.Errorf("npm: version %s: %w", pv.Version, err)
	}
	return nil
}

// attestations reads the bundles stored in c, each by the path of the
// tarball it is beside, for a reindex. read holds the bundles already read,
// by content, so the reindex's transaction reads only what changed.
func attestations(
	ctx context.Context, env format.Env, c repo.Config, read map[string]*Attestation,
) (map[string]*Attestation, error) {
	hits, err := env.Store.Items().
		Search(ctx, fileQuery(c, "*"+AttestationSuffix, false), aql.Options{})
	if err != nil {
		return nil, fmt.Errorf("npm: bundles of %s: %w", c.Key, err)
	}
	out := map[string]*Attestation{}
	for _, h := range hits {
		p, ok := attested(h.Item.FullPath())
		if !ok {
			continue
		}
		sha := h.Item.Actual.SHA256
		a, done := read[sha]
		if !done {
			if a, err = readAttestation(ctx, env.Blobs, sha, h.Item.Size); err != nil {
				return nil, err
			}
			if a != nil {
				// The index needs what the statement says, not the bundle,
				// and a repository may hold a bundle for every version.
				a.Bundle = nil
			}
			read[sha] = a
		}
		out[p] = a
	}
	return out, nil
}
