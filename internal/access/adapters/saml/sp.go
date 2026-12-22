package saml

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	crewsaml "github.com/crewjam/saml"
	"github.com/crewjam/saml/x/samlsp"
	"github.com/crewjam/saml/x/samlsp/replay"
	"github.com/go-chi/chi/v5"
	dsig "github.com/russellhaering/goxmldsig"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	samlsettings "github.com/weaveplatform/artifactweave/internal/access/core/saml"
)

// MaxResponse caps the body the assertion consumer service reads, as the
// infraweave reference's MaxResponse does [I]. A signed Response with an
// encrypted assertion and many group values is a few tens of kilobytes.
const MaxResponse = 1 << 20

// The two routes the adapter serves on native_login.origin (research 44,
// XR-15). ACSPattern is the 7.x ACS path; MetadataPattern is artifactweave's
// own [I]. {name} selects the setting at request time, so a setting created
// after start needs no new route.
//
// LegacyACSPattern is 7.x's older ACS, which names no setting: an IdP
// configured with it is answered 307 to the setting's ACS (XR-15).
const (
	ACSPattern       = "/ui/api/v1/auth/saml/loginResponse/{name}"
	MetadataPattern  = "/ui/api/v1/auth/saml/metadata/{name}"
	LegacyACSPattern = "/artifactory/ui/saml/loginResponse"
	acsPrefix        = "/ui/api/v1/auth/saml/loginResponse/"
	metadataPrefix   = "/ui/api/v1/auth/saml/metadata/"
	nativePage       = "/ui/native-login"
)

// clockSkew is ruling R8's 60 s, set with WithClockSkew and never through
// package saml's global MaxClockSkew, which every Config in the process
// would share.
const clockSkew = 60 * time.Second

// recordLifetime must match the session service's pendingLifetime (300 s,
// research 44 XR-14): a request record outliving its state would only
// waste a slot, one expiring first would refuse a sign-in in time.
const recordLifetime = 5 * time.Minute

// maxRecords bounds the request records, as the session service bounds its
// pending sign-ins: a browser that starts many sign-ins and finishes none
// evicts the oldest records, never grows the map.
const maxRecords = 1024

// Settings is what the adapter reads: the revisioned snapshot in its own
// guarded transaction (Snapshot) or in the caller's (Current), and the SP
// key pair, generated on first need. samlsettings.Service implements it.
type Settings interface {
	Snapshot(ctx context.Context) (samlsettings.Snapshot, error)
	Current(ctx context.Context) (samlsettings.Snapshot, error)
	SPKey(ctx context.Context) (samlsettings.SPKey, error)
}

var _ Settings = samlsettings.Service{}

// Deps configure the adapter.
type Deps struct {
	// Settings are the SAML settings and the SP key.
	Settings Settings
	// Origin is native_login.origin, the only origin any URL the adapter
	// builds is on, and the SP entity ID (research 44, XR-15). NativeLogin
	// is native_login.enabled: SSO sign-in exists only while it is on with
	// a valid origin (owner decision 16).
	Origin      string
	NativeLogin bool
	// Clock is the time the IdP's answers are judged by; nil means the
	// system clock. Now times the request records; nil means time.Now.
	Clock *dsig.Clock
	Now   func() time.Time
	// Log receives refusals, by setting name and error class only; nil means
	// slog.Default().
	Log *slog.Logger
	// LDAP finds a signed-in user's groups through a setting's
	// ldap_group_settings. Its zero value finds none, and each named group
	// setting is then skipped with a warning.
	LDAP LDAPGroups
}

// Service is the SAML sign-in adapter of one process: the login.Source of
// its providers, the login.Adapter that serves their callbacks, and the one
// replay record and request records every setting's Config shares.
type Service struct {
	d Deps
	// replay is shared by every Config the process builds: a Config's own
	// default record would accept an assertion again once a settings write
	// rebuilt it.
	replay *replay.Memory

	mu      sync.Mutex
	configs map[string]cachedConfig
	records map[[32]byte]record
	mounted map[chi.Router]bool
}

// cachedConfig is one setting's Config under the revisions it was built at.
type cachedConfig struct {
	key string
	cfg *samlsp.Config
}

// record is what Redirect keeps for the ACS, keyed by the state's digest.
type record struct {
	name, requestID, issuer, revision string
	expires                           time.Time
}

// New returns the adapter over d.
func New(d Deps) *Service {
	return &Service{
		d: d, replay: replay.NewMemory(), configs: map[string]cachedConfig{},
		records: map[[32]byte]record{}, mounted: map[chi.Router]bool{},
	}
}

func (s *Service) now() time.Time {
	if s.d.Now == nil {
		return time.Now()
	}
	return s.d.Now()
}

func (s *Service) log() *slog.Logger {
	if s.d.Log == nil {
		return slog.Default()
	}
	return s.d.Log
}

// nativeOn reports owner decision 16's condition.
func nativeOn(enabled bool, origin string) bool {
	return enabled && accessapi.ValidNativeOrigin(origin)
}

// enabled reports whether st signs anyone in under snap.
func enabled(st samlsettings.Setting, snap samlsettings.Snapshot, native bool) bool {
	return native && snap.General.Enable && st.EnableIntegration
}

// revisionOf is the provider revision publication rechecks: any write of the
// setting or of the general switch changes it (research 44, XR-13). The SP
// key's first write changes neither.
func revisionOf(st samlsettings.Setting, snap samlsettings.Snapshot) string {
	return st.Revision + "." + snap.GeneralRevision
}

// acsURL and metadataURL are a setting's endpoints on the origin.
func (s *Service) acsURL(name string) string { return s.d.Origin + acsPrefix + url.PathEscape(name) }

// idpCertificate is the base64 DER of the setting's certificate, which
// validation accepts as a PEM block or as base64 DER.
func idpCertificate(raw string) string {
	if block, _ := pem.Decode([]byte(raw)); block != nil {
		return base64.StdEncoding.EncodeToString(block.Bytes)
	}
	return strings.Join(strings.Fields(raw), "")
}

// idpMetadata is the IdP as the setting describes it; nothing is fetched.
// Its entity ID is service_provider_name, the "Identity Provider Entity ID
// (Issuer)" of 7.161.13 and later (Q-ENTITY).
func idpMetadata(st samlsettings.Setting) *crewsaml.EntityDescriptor {
	return &crewsaml.EntityDescriptor{
		EntityID: st.ServiceProviderName,
		IDPSSODescriptors: []crewsaml.IDPSSODescriptor{{
			SSODescriptor: crewsaml.SSODescriptor{RoleDescriptor: crewsaml.RoleDescriptor{
				ProtocolSupportEnumeration: "urn:oasis:names:tc:SAML:2.0:protocol",
				KeyDescriptors: []crewsaml.KeyDescriptor{{
					Use: "signing",
					KeyInfo: crewsaml.KeyInfo{X509Data: crewsaml.X509Data{
						X509Certificates: []crewsaml.X509Certificate{{Data: idpCertificate(st.Certificate)}},
					}},
				}},
			}},
			SingleSignOnServices: []crewsaml.Endpoint{{Binding: crewsaml.HTTPRedirectBinding, Location: st.LoginURL}},
		}},
	}
}

// config is st's Config, cached under the setting's and the general
// revision and the SP certificate, so a settings write or a new key builds
// a new one; the stale one is dropped as it is replaced.
func (s *Service) config(st samlsettings.Setting, snap samlsettings.Snapshot, key samlsettings.SPKey) (*samlsp.Config, error) {
	fp := sha256.Sum256(key.Certificate.Raw)
	cacheKey := revisionOf(st, snap) + "." + base64.RawURLEncoding.EncodeToString(fp[:])
	s.mu.Lock()
	if c, ok := s.configs[st.Name]; ok && c.key == cacheKey {
		s.mu.Unlock()
		return c.cfg, nil
	}
	s.mu.Unlock()
	opts := []samlsp.Option{
		samlsp.WithSigningKey(key.Key, key.Certificate),
		samlsp.SignAuthnRequests,
		samlsp.WithSignatureMethod(dsig.RSASHA256SignatureMethod),
		samlsp.WithACSURL(s.acsURL(st.Name)),
		samlsp.WithClockSkew(clockSkew),
		samlsp.WithReplayState(s.replay),
		// JFrog's IdP guides send the username as an unspecified NameID;
		// x/samlsp would otherwise ask for a transient one, which is never
		// a username (research 44, XR-03).
		samlsp.WithNameIDFormat(crewsaml.UnspecifiedNameIDFormat),
	}
	if s.d.Clock != nil {
		opts = append(opts, samlsp.WithClock(s.d.Clock))
	}
	if st.UseEncryptedAssertion {
		// The same key, as the IdP encrypts to the one certificate the
		// metadata publishes for encryption (ruling R8).
		opts = append(opts, samlsp.WithEncryptionKey(key.Key, key.Certificate))
	}
	cfg, err := samlsp.New(s.d.Origin, samlsp.StaticMetadata(idpMetadata(st)), opts...)
	if err != nil {
		return nil, fmt.Errorf("saml: setting %s: %w", st.Name, err)
	}
	s.mu.Lock()
	s.configs[st.Name] = cachedConfig{key: cacheKey, cfg: cfg}
	s.mu.Unlock()
	return cfg, nil
}

// forget drops the Configs of settings snap no longer names.
func (s *Service) forget(snap samlsettings.Snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name := range s.configs {
		if _, ok := snap.Setting(name); !ok {
			delete(s.configs, name)
		}
	}
}

// remember keeps rec for the ACS under state's digest, evicting expired
// records and then, at maxRecords, the one that expires first.
func (s *Service) remember(state string, rec record) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, r := range s.records {
		if !now.Before(r.expires) {
			delete(s.records, k)
		}
	}
	for len(s.records) >= maxRecords {
		var oldest [32]byte
		var at time.Time
		for k, r := range s.records {
			if at.IsZero() || r.expires.Before(at) {
				oldest, at = k, r.expires
			}
		}
		delete(s.records, oldest)
	}
	s.records[sha256.Sum256([]byte(state))] = rec
}

// take removes and returns the record of state; false when there is none
// or it has expired. It is consumed before the Response is verified, so a
// resubmitted Response finds no record (research 44, XR-14).
// peek is the record kept under state, left in place for the ACS the
// legacy route sends the browser on to.
func (s *Service) peek(state string) (record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[sha256.Sum256([]byte(state))]
	if !ok || !s.now().Before(rec.expires) {
		return record{}, false
	}
	return rec, true
}

func (s *Service) take(state string) (record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := sha256.Sum256([]byte(state))
	rec, ok := s.records[k]
	delete(s.records, k)
	if !ok || !s.now().Before(rec.expires) {
		return record{}, false
	}
	return rec, true
}

// errSetting refuses a sign-in through a setting that is missing or not
// enabled now.
var errSetting = errors.New("saml: no enabled SAML setting has that name")

// setting finds the enabled setting name in a fresh snapshot.
func (s *Service) setting(ctx context.Context, name string) (samlsettings.Setting, samlsettings.Snapshot, error) {
	snap, err := s.d.Settings.Snapshot(ctx)
	if err != nil {
		return samlsettings.Setting{}, samlsettings.Snapshot{}, fmt.Errorf("saml: settings: %w", err)
	}
	s.forget(snap)
	st, ok := snap.Setting(name)
	if !ok || !enabled(st, snap, nativeOn(s.d.NativeLogin, s.d.Origin)) {
		return samlsettings.Setting{}, snap, errSetting
	}
	return st, snap, nil
}
