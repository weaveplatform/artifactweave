package bundlev2

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// evidenceProvider is the provider id of the evidence the server writes, as
// captured.
const evidenceProvider = "jfrog"

// ErrNoPair is what Write answers, beside the signer's refusal, when
// neither the pair named nor the default one is stored. A caller that
// prepares again, outside its transaction, can repeat the write.
var ErrNoPair = errors.New("no key pair to sign with")

// EvidenceWriter writes the evidence the server makes about a version. With
// a nil Recorder, a server without the evidence module, it writes, removes
// and prepares nothing, and none of that is an error.
type EvidenceWriter struct {
	Signer   Signer
	Recorder evidenceapi.Recorder
	// Versions gives a version's statement its SHA-256.
	Versions port.VersionStore
}

// GeneratedEvidence is one evidence about a version: the file's name, what
// is stated, and the key pair, stage, creator and time the statement and
// the record carry.
type GeneratedEvidence struct {
	Name, PredicateType string
	Predicate           any
	KeyName, Stage      string
	CreatedBy           string
	At                  time.Time
}

// generatedStatement is the in-toto statement of a GeneratedEvidence, its
// members in the order jf writes them.
type generatedStatement struct {
	Type          string             `json:"_type"` //nolint:tagliatelle // in-toto's member name
	Subject       []generatedSubject `json:"subject"`
	PredicateType string             `json:"predicateType"` //nolint:tagliatelle // in-toto's member name
	Predicate     any                `json:"predicate"`
	CreatedAt     string             `json:"createdAt"` //nolint:tagliatelle // JFrog's member name
	CreatedBy     string             `json:"createdBy"` //nolint:tagliatelle // JFrog's member name
	Stage         string             `json:"stage,omitempty"`
}

type generatedSubject struct {
	Digest map[string]string `json:"digest"`
}

// noPair reports whether err is the signer's refusal of a pair that is not
// stored.
func noPair(err error) bool {
	var refused *apierror.Error
	return errors.As(err, &refused) && refused.Status == http.StatusNotFound
}

// Prepare makes sure that the pair Write will sign with for keyName exists.
// A pair that is gone is replaced by the default one, which is created on
// first use; that is why a caller prepares before it opens the transaction
// it writes in (Signer.Prepare).
func (w EvidenceWriter) Prepare(ctx context.Context, keyName string) error {
	if w.Recorder == nil {
		return nil
	}
	_, err := w.Signer.Prepare(ctx, keyName)
	if keyName != "" && noPair(err) {
		_, err = w.Signer.Prepare(ctx, "")
	}
	return err
}

// Write signs e's predicate as a statement about the signed statement of k
// and stores it under e.Name, in the transaction in ctx. A key pair that is
// gone since is replaced by the default one [I]; without that one either
// the error wraps ErrNoPair. An error wrapping
// kernel.ErrConflict means that the version has evidence of that name
// already: nothing was stored and the transaction is still usable, so a
// caller that repeats a write can take it as done.
func (w EvidenceWriter) Write(ctx context.Context, k model.VersionKey, e GeneratedEvidence) error {
	if w.Recorder == nil {
		return nil
	}
	v, err := w.Versions.Get(ctx, k)
	if err != nil {
		return fmt.Errorf("read release bundle %s: %w", k, err)
	}
	// Without HTML escaping, as the evidence module writes the statements
	// it prepares for clients.
	var payload bytes.Buffer
	enc := json.NewEncoder(&payload)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(generatedStatement{
		Type: StatementType, Subject: []generatedSubject{{Digest: map[string]string{"sha256": v.ManifestSHA256}}},
		PredicateType: e.PredicateType, Predicate: e.Predicate,
		CreatedAt: e.At.UTC().Format(timestampLayout), CreatedBy: e.CreatedBy, Stage: e.Stage,
	}); err != nil {
		return fmt.Errorf("evidence %s of release bundle %s: %w", e.Name, k, err)
	}
	signed := bytes.TrimSuffix(payload.Bytes(), []byte("\n"))
	envelope, keyID, err := w.Signer.SealPayload(ctx, e.KeyName, signed)
	if e.KeyName != "" && noPair(err) {
		envelope, keyID, err = w.Signer.SealPayload(ctx, "", signed)
	}
	if noPair(err) {
		err = fmt.Errorf("%w: %w", ErrNoPair, err)
	}
	if err != nil {
		return fmt.Errorf("sign the evidence %s of release bundle %s: %w", e.Name, k, err)
	}
	if _, err := w.Recorder.Record(ctx, evidenceapi.Generated{
		Repository: k.Repository, SubjectPath: k.ManifestPath(), Name: e.Name,
		Envelope: envelope, KeyAlias: keyID, ProviderID: evidenceProvider, CreatedBy: e.CreatedBy, CreatedAt: e.At,
	}); err != nil {
		return fmt.Errorf("store the evidence %s of release bundle %s: %w", e.Name, k, err)
	}
	return nil
}

// Remove removes the evidence called name about the version k, in the
// transaction in ctx. None of that name is not an error.
func (w EvidenceWriter) Remove(ctx context.Context, k model.VersionKey, name string) error {
	if w.Recorder == nil {
		return nil
	}
	if err := w.Recorder.Remove(ctx, k.Repository, k.ManifestPath(), name); err != nil {
		return fmt.Errorf("remove the evidence %s of release bundle %s: %w", name, k, err)
	}
	return nil
}
