package accesshttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

var keyCreated = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

// trustedKeyFixture is an armoured OpenPGP public key, expiring after
// lifetime when it is not zero, and its private key armoured.
func trustedKeyFixture(t *testing.T, name string, lifetime time.Duration) (public, private string) {
	t.Helper()
	cfg := &packet.Config{
		Algorithm: packet.PubKeyAlgoEdDSA, Time: func() time.Time { return keyCreated },
		KeyLifetimeSecs: uint32(lifetime / time.Second),
	}
	e, err := openpgp.NewEntity(name, "", name+"@example.invalid", cfg)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(blockType string, serialize func(io.Writer) error) string {
		var out bytes.Buffer
		w, err := armor.Encode(&out, blockType, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := serialize(w); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	public = encode(openpgp.PublicKeyType, e.Serialize)
	private = encode(openpgp.PrivateKeyType, func(w io.Writer) error { return e.SerializePrivate(w, nil) })
	return public, private
}

// visit is the status and body the strict server writes for res, or for err
// the status its error handler answers with.
func visit[R any](t *testing.T, res R, err error, write func(R, http.ResponseWriter) error) (int, string) {
	t.Helper()
	if err != nil {
		var ae *apierror.Error
		if errors.As(err, &ae) {
			return ae.Status, ae.Error()
		}
		return errStatus(err), err.Error()
	}
	rec := httptest.NewRecorder()
	if err := write(res, rec); err != nil {
		t.Fatal(err)
	}
	return rec.Code, rec.Body.String()
}

func postTrusted(t *testing.T, ctx context.Context, s *SecurityAPI, body *artgen.TrustedKeyInput) (int, string) {
	t.Helper()
	res, err := s.SetDistributionPublicGpgKey(ctx, artgen.SetDistributionPublicGpgKeyRequestObject{Body: body})
	return visit(t, res, err, func(r artgen.SetDistributionPublicGpgKeyResponseObject, w http.ResponseWriter) error {
		return r.VisitSetDistributionPublicGpgKeyResponse(w)
	})
}

func listTrusted(t *testing.T, ctx context.Context, s *SecurityAPI) (int, string) {
	t.Helper()
	res, err := s.GetTrustedKeys(ctx, artgen.GetTrustedKeysRequestObject{})
	return visit(t, res, err, func(r artgen.GetTrustedKeysResponseObject, w http.ResponseWriter) error {
		return r.VisitGetTrustedKeysResponse(w)
	})
}

func deleteTrusted(t *testing.T, ctx context.Context, s *SecurityAPI, kid string) (int, string) {
	t.Helper()
	res, err := s.DeleteTrustedKey(ctx, artgen.DeleteTrustedKeyRequestObject{KeyId: kid})
	return visit(t, res, err, func(r artgen.DeleteTrustedKeyResponseObject, w http.ResponseWriter) error {
		return r.VisitDeleteTrustedKeyResponse(w)
	})
}

func ptr(s string) *string { return &s }

// TestUnitTrustedKeys: both body forms answer 201 with the derived fields and
// the key byte for byte; the list holds every key; delete answers 204 and
// then 404.
func TestUnitTrustedKeys(t *testing.T) {
	ctx := asAdmin(context.Background())
	s := New(Deps{Store: inmem.New()}).Security

	if code, body := listTrusted(t, ctx, s); code != http.StatusOK || strings.TrimSpace(body) != `{"keys":[]}` {
		t.Fatalf("empty list = %d %s", code, body)
	}

	provider, _ := trustedKeyFixture(t, "provider", 0)
	documented, _ := trustedKeyFixture(t, "documented", 24*time.Hour)
	var created []map[string]any
	for name, in := range map[string]*artgen.TrustedKeyInput{
		"key":        {Alias: "provider", Key: &provider},
		"public_key": {Alias: "documented", PublicKey: &documented},
	} {
		code, body := postTrusted(t, ctx, s, in)
		if code != http.StatusCreated {
			t.Fatalf("%s form: %d %s", name, code, body)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		want := provider
		if in.PublicKey != nil {
			want = documented
		}
		if got["key"] != want || got["alias"] != in.Alias || len(got["kid"].(string)) != 32 ||
			len(got["fingerprint"].(string)) != 40 || got["issued_on"] != "2026-03-04T05:06:07Z" ||
			got["issued_by"] != in.Alias+" <"+in.Alias+"@example.invalid>" {
			t.Fatalf("%s form: %s", name, body)
		}
		_, expires := got["valid_until"]
		if expires != (in.PublicKey != nil) {
			t.Fatalf("%s form: valid_until present %v: %s", name, expires, body)
		}
		if expires && got["valid_until"] != "2026-03-05T05:06:07Z" {
			t.Fatalf("%s form: valid_until %v", name, got["valid_until"])
		}
		created = append(created, got)
	}

	// Both fields may be sent when they agree.
	same, _ := trustedKeyFixture(t, "same", 0)
	if code, body := postTrusted(t, ctx, s, &artgen.TrustedKeyInput{Alias: "same", Key: &same, PublicKey: &same}); code != http.StatusCreated {
		t.Fatalf("equal key and public_key: %d %s", code, body)
	}

	code, body := listTrusted(t, ctx, s)
	var listed struct{ Keys []map[string]any }
	if err := json.Unmarshal([]byte(body), &listed); err != nil || code != http.StatusOK || len(listed.Keys) != 3 {
		t.Fatalf("list = %d %s", code, body)
	}
	for _, c := range created {
		found := false
		for _, l := range listed.Keys {
			if l["kid"] == c["kid"] {
				found = true
				if l["key"] != c["key"] || l["issued_on"] != c["issued_on"] || l["valid_until"] != c["valid_until"] {
					t.Errorf("listed %v, created %v", l, c)
				}
			}
		}
		if !found {
			t.Errorf("%v is not listed", c["alias"])
		}
	}

	kid := created[0]["kid"].(string)
	if code, body := deleteTrusted(t, ctx, s, kid); code != http.StatusNoContent || body != "" {
		t.Fatalf("delete = %d %q", code, body)
	}
	if code, body := deleteTrusted(t, ctx, s, kid); code != http.StatusNotFound {
		t.Fatalf("second delete = %d %s", code, body)
	}
}

// TestUnitTrustedKeyRefusals: every refusal answers 400, and none echoes the
// key material it was sent.
func TestUnitTrustedKeyRefusals(t *testing.T) {
	ctx := asAdmin(context.Background())
	s := New(Deps{Store: inmem.New()}).Security
	public, private := trustedKeyFixture(t, "taken", 0)
	other, _ := trustedKeyFixture(t, "other", 0)
	if code, body := postTrusted(t, ctx, s, &artgen.TrustedKeyInput{Alias: "taken", Key: &public}); code != http.StatusCreated {
		t.Fatalf("seed: %d %s", code, body)
	}
	lines := strings.Split(strings.TrimSpace(public), "\n")
	truncated := strings.Join(lines[:len(lines)-3], "\n") + "\n" + lines[len(lines)-1]
	privateLine := strings.Split(private, "\n")[2]
	for name, tc := range map[string]struct {
		in   *artgen.TrustedKeyInput
		want string
	}{
		"no body":        {nil, "body is required"},
		"taken alias":    {&artgen.TrustedKeyInput{Alias: "taken", Key: &other}, "alias 'taken' already exists"},
		"missing alias":  {&artgen.TrustedKeyInput{Key: &other}, "alias is required"},
		"missing key":    {&artgen.TrustedKeyInput{Alias: "a"}, "'public_key' or 'key' is required"},
		"empty key":      {&artgen.TrustedKeyInput{Alias: "a", Key: ptr(""), PublicKey: ptr("")}, "'public_key' or 'key' is required"},
		"two keys":       {&artgen.TrustedKeyInput{Alias: "a", Key: &other, PublicKey: &public}, "not two different keys"},
		"private key":    {&artgen.TrustedKeyInput{Alias: "a", Key: &private}, "Invalid public key"},
		"truncated":      {&artgen.TrustedKeyInput{Alias: "a", PublicKey: &truncated}, "Invalid public key"},
		"two key blocks": {&artgen.TrustedKeyInput{Alias: "a", Key: ptr(other + "\n" + public)}, "exactly one key"},
	} {
		t.Run(name, func(t *testing.T) {
			code, body := postTrusted(t, ctx, s, tc.in)
			if code != http.StatusBadRequest || !strings.Contains(body, tc.want) {
				t.Fatalf("%d %s, want 400 with %q", code, body, tc.want)
			}
			for _, secret := range []string{lines[2], privateLine} {
				if strings.Contains(body, secret) {
					t.Fatalf("answer echoes key material: %s", body)
				}
			}
		})
	}
	code, body := listTrusted(t, ctx, s)
	if code != http.StatusOK || strings.Count(body, `"kid"`) != 1 {
		t.Fatalf("refusals stored keys: %s", body)
	}
}

// keysUntouched is a store whose key store must not be reached.
type keysUntouched struct {
	*inmem.Store
	t *testing.T
}

func (k keysUntouched) Keys() port.KeyStore {
	k.t.Error("the key store was reached before the caller was authorised")
	return k.Store.Keys()
}

// TestUnitTrustedKeysAdminOnly: anonymous answers 401 and a user who is not
// an administrator 403 on all three operations, before the store is read.
func TestUnitTrustedKeysAdminOnly(t *testing.T) {
	s := New(Deps{Store: keysUntouched{Store: inmem.New(), t: t}}).Security
	key, _ := trustedKeyFixture(t, "gate", 0)
	for name, tc := range map[string]struct {
		ctx  context.Context
		want int
	}{
		"anonymous": {context.Background(), http.StatusUnauthorized},
		"user":      {kernel.WithPrincipal(context.Background(), kernel.Principal{Name: "ann"}), http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			if code, _ := listTrusted(t, tc.ctx, s); code != tc.want {
				t.Errorf("list = %d, want %d", code, tc.want)
			}
			if code, _ := postTrusted(t, tc.ctx, s, &artgen.TrustedKeyInput{Alias: "a", Key: &key}); code != tc.want {
				t.Errorf("create = %d, want %d", code, tc.want)
			}
			if code, _ := deleteTrusted(t, tc.ctx, s, "kid"); code != tc.want {
				t.Errorf("delete = %d, want %d", code, tc.want)
			}
		})
	}
}

// failingTrustedKeys fails every trusted key call with errBoom.
type failingTrustedKeys struct{ port.KeyStore }

func (failingTrustedKeys) CreateTrustedKey(context.Context, model.TrustedKey) error { return errBoom }

func (failingTrustedKeys) TrustedKeys(context.Context) ([]model.TrustedKey, error) {
	return nil, errBoom
}
func (failingTrustedKeys) DeleteTrustedKey(context.Context, string) error { return errBoom }

type failingKeysStore struct{ *inmem.Store }

func (f failingKeysStore) Keys() port.KeyStore { return failingTrustedKeys{f.Store.Keys()} }

// TestUnitTrustedKeysStoreFailure: a store failure is a 500 that names
// nothing internal.
func TestUnitTrustedKeysStoreFailure(t *testing.T) {
	ctx := asAdmin(context.Background())
	s := New(Deps{Store: failingKeysStore{inmem.New()}}).Security
	key, _ := trustedKeyFixture(t, "fail", 0)
	if code, body := listTrusted(t, ctx, s); code != http.StatusInternalServerError || strings.Contains(body, "boom") {
		t.Errorf("list = %d %s", code, body)
	}
	if code, body := postTrusted(t, ctx, s, &artgen.TrustedKeyInput{Alias: "a", Key: &key}); code != http.StatusInternalServerError || strings.Contains(body, "boom") {
		t.Errorf("create = %d %s", code, body)
	}
	if code, body := deleteTrusted(t, ctx, s, "kid"); code != http.StatusInternalServerError || strings.Contains(body, "boom") {
		t.Errorf("delete = %d %s", code, body)
	}
}
