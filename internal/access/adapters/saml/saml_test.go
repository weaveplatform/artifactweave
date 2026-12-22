package saml

import (
	"errors"
	"net/http"
	"testing"

	crewsaml "github.com/crewjam/saml"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// signedIn asserts that the last POST completed the sign-in for alice.
func signedIn(t *testing.T, w *world, code int, state string) accessapi.ExternalAssertion {
	t.Helper()
	got, _ := w.last()
	if code != http.StatusOK || got.err != nil {
		t.Fatalf("valid sign-in refused: %d %v", code, got.err)
	}
	if got.c.State != state || got.c.ProviderState != "" {
		t.Fatalf("completion %+v", got.c)
	}
	return got.c.Assertion
}

// TestUnitSAMLLoginFaults posts each of QUA-01's faults, and a misdirected
// and a transient-NameID Response, to the ACS of a setting that trusts
// Primary: every one reaches Complete as a refusal, with no assertion, and
// the valid control signs alice in with her email and groups.
func TestUnitSAMLLoginFaults(t *testing.T) {
	w := newWorld(t)
	w.create(w.setting("corp"))
	w.trust("corp", false, testOrigin+acsPrefix+"other")

	t.Run("valid", func(t *testing.T) {
		a, state := w.signIn("corp", user())
		got := signedIn(t, w, w.post("corp", a).Code, state)
		if got.Username != "alice" || got.Email != "alice@example.test" || !got.GroupsRead ||
			len(got.Groups) != 2 || got.Groups[0] != "Ops" || got.Provider.String() != "saml:corp" || got.Subject == "" {
			t.Fatalf("assertion %+v", got)
		}
	})
	type refusal struct {
		name string
		id   accesstest.SAMLIdentity
		// cause is what the refusal must match; nil where package saml
		// refuses with an unclassified error (a missing signature).
		cause error
	}
	// The cause each fault must be refused for, so that no fault passes
	// by failing an earlier, unrelated check.
	causes := map[accesstest.SAMLFault]error{
		accesstest.FaultSAMLWrongSignature:    crewsaml.ErrInvalidSignature,
		accesstest.FaultSAMLWrongIssuer:       crewsaml.ErrIssuerMismatch,
		accesstest.FaultSAMLWrongAudience:     crewsaml.ErrAudienceMismatch,
		accesstest.FaultSAMLExpired:           crewsaml.ErrExpired,
		accesstest.FaultSAMLReplay:            crewsaml.ErrAssertionReplayed,
		accesstest.FaultSAMLWrongInResponseTo: crewsaml.ErrRequestIDMismatch,
		accesstest.FaultSAMLSHA1:              crewsaml.ErrUnsupported,
	}
	cases := make([]refusal, 0, len(accesstest.SAMLFaults)+2)
	for _, f := range accesstest.SAMLFaults {
		id := user()
		id.Faults = []accesstest.SAMLFault{f}
		cases = append(cases, refusal{string(f), id, causes[f]})
	}
	misdirected := user()
	misdirected.ACS = testOrigin + acsPrefix + "other"
	transient := user()
	transient.Format = "urn:oasis:names:tc:SAML:2.0:nameid-format:transient"
	cases = append(cases,
		refusal{"wrong-destination", misdirected, crewsaml.ErrDestinationMismatch},
		refusal{"transient-name-id", transient, errSubject})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.id.Faults != nil && c.id.Faults[0] == accesstest.FaultSAMLReplay {
				// The replay reuses the ID of the assertion answered last,
				// which must be one the adapter accepted.
				a, state := w.signIn("corp", user())
				signedIn(t, w, w.post("corp", a).Code, state)
			}
			a, state := w.signIn("corp", c.id)
			_, before := w.last()
			rec := w.post("corp", a)
			got, after := w.last()
			if rec.Code != http.StatusUnauthorized || after != before+1 || got.err == nil || got.c.State != state ||
				got.c.Assertion.Username != "" {
				t.Fatalf("%s accepted: %d %+v", c.name, rec.Code, got)
			}
			if c.cause != nil && !errors.Is(got.err, c.cause) {
				t.Fatalf("%s refused for %v (%s), want %v", c.name, got.err, errorClass(got.err), c.cause)
			}
		})
	}
}
