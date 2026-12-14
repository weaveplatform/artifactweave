package revocation

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

// The refusal errors distinguish a revoked certificate, a stale list and an
// issuer that cannot vouch for a chain. ErrInvalid marks unusable input files.
var (
	ErrRevoked    = errors.New("certificate revoked")
	ErrStale      = errors.New("issuer revocation list stale")
	ErrUnverified = errors.New("certificate issuer unverified")
	ErrInvalid    = errors.New("invalid revocation configuration")
)

// Options selects locally managed trust material and runtime diagnostics.
type Options struct {
	CRLFiles, IssuerFiles []string
	Now                   func() time.Time
	Meters                metric.MeterProvider
	Log                   *slog.Logger
}

// Set publishes immutable snapshots so TLS verification never waits on file I/O.
type Set struct {
	files              []file
	now                func() time.Time
	log                *slog.Logger
	current            atomic.Pointer[snapshot]
	reload             sync.Mutex
	sums               [][sha256.Size]byte
	callbacksMu        sync.Mutex
	callbacks          map[*func()]func()
	reportMu           sync.Mutex
	last               map[reportKey]time.Time
	refusals, failures metric.Int64Counter
	nextUpdate         metric.Int64Gauge
}

type reportKey struct {
	file        file
	cause       string
	staleIssuer issuerID
}

// Off returns a disabled set.
func Off() *Set { return &Set{} }

// Enabled reports whether a CRL policy was loaded.
func (s *Set) Enabled() bool { return s != nil && s.current.Load() != nil }

// Load checks the files before enabling the policy.
func Load(o Options) (*Set, error) {
	if len(o.CRLFiles) == 0 {
		if len(o.IssuerFiles) > 0 {
			return nil, &fileError{file{path: o.IssuerFiles[0], issuer: true}, fmt.Errorf("%w: issuer without CRL files", ErrInvalid)}
		}
		return Off(), nil
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Meters == nil {
		o.Meters = noop.NewMeterProvider()
	}
	s := &Set{now: o.Now, log: o.Log, last: make(map[reportKey]time.Time), callbacks: make(map[*func()]func())}
	for i, p := range o.IssuerFiles {
		s.files = append(s.files, file{path: p, index: i, issuer: true})
	}
	for i, p := range o.CRLFiles {
		s.files = append(s.files, file{path: p, index: i})
	}
	m := o.Meters.Meter("github.com/weaveplatform/artifactweave/internal/platform/revocation")
	var err error
	if s.refusals, err = m.Int64Counter("artifactweave.outbound_tls.refusals"); err != nil {
		return nil, fmt.Errorf("register refusal counter: %w", err)
	}
	if s.failures, err = m.Int64Counter("artifactweave.outbound_tls.crl_reload_failures"); err != nil {
		return nil, fmt.Errorf("register reload counter: %w", err)
	}
	if s.nextUpdate, err = m.Int64Gauge("artifactweave.outbound_tls.crl_next_update_timestamp", metric.WithUnit("s")); err != nil {
		return nil, fmt.Errorf("register next update gauge: %w", err)
	}
	if _, err = s.read(); err != nil {
		return nil, err
	}
	return s, nil
}

// Apply preserves normal verification and a caller's existing callback.
func (s *Set) Apply(cfg *tls.Config, family string) *tls.Config {
	if !s.Enabled() {
		return cfg
	}
	cfg = cfg.Clone()
	prior := cfg.VerifyConnection
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if prior != nil {
			if err := prior(cs); err != nil {
				return err
			}
		}
		return s.Check(cs, family)
	}
	return cfg
}

type refusal struct {
	err              error
	reason, position string
	cert             *x509.Certificate
}

func (p *snapshot) checkChain(chain []*x509.Certificate, now time.Time) *refusal {
	if len(chain) == 0 {
		return &refusal{err: ErrUnverified, reason: "crl_unverified", position: "leaf"}
	}
	for i, cert := range chain[:len(chain)-1] {
		name := string(cert.RawIssuer)
		if !p.names[name] {
			continue
		}
		position := "leaf"
		if i > 0 {
			position = "intermediate"
		}
		l := p.lists[issuerID{name, string(chain[i+1].RawSubjectPublicKeyInfo)}]
		if l == nil {
			return &refusal{ErrUnverified, "crl_unverified", position, cert}
		}
		if !now.Before(l.next) {
			return &refusal{ErrStale, "stale_crl", position, cert}
		}
		if _, found := l.revoked[cert.SerialNumber.String()]; found {
			return &refusal{ErrRevoked, "revoked", position, cert}
		}
	}
	return nil
}

// Check accepts a connection when any normally verified path is clean.
//
//nolint:contextcheck // TLS supplies a ConnectionState without a request context.
func (s *Set) Check(cs tls.ConnectionState, family string) error {
	if !s.Enabled() {
		return nil
	}
	p := s.current.Load()
	now := s.now()
	var first *refusal
	for _, chain := range cs.VerifiedChains {
		r := p.checkChain(chain, now)
		if r == nil {
			return nil
		}
		if first == nil {
			first = r
		}
	}
	if first == nil {
		first = &refusal{err: ErrUnverified, reason: "crl_unverified", position: "leaf"}
		if len(cs.PeerCertificates) > 0 {
			first.cert = cs.PeerCertificates[0]
		}
	}
	serial, issuer := "", ""
	if first.cert != nil {
		serial, issuer = first.cert.SerialNumber.String(), first.cert.Issuer.String()
	}
	s.log.Warn("outbound TLS connection refused", "family", family, "reason", first.reason, "position", first.position, "serial", serial, "issuer", issuer)
	s.refusals.Add(context.Background(), 1, metric.WithAttributes(attribute.String("family", family), attribute.String("reason", first.reason)))
	return first.err
}

// OnChange subscribes to published changes and returns an idempotent cancellation.
// Subscribers run concurrently. Reload waits for all of them before returning.
func (s *Set) OnChange(f func()) func() {
	if !s.Enabled() || f == nil {
		return func() {}
	}
	s.callbacksMu.Lock()
	s.callbacks[&f] = f
	s.callbacksMu.Unlock()
	return func() { s.callbacksMu.Lock(); delete(s.callbacks, &f); s.callbacksMu.Unlock() }
}

// Reload leaves the complete previous snapshot in force on any error.
//
//nolint:contextcheck // Operator-triggered reloads and the timer share this context-free API.
func (s *Set) Reload() (bool, error) {
	if !s.Enabled() {
		return false, nil
	}
	s.reload.Lock()
	changed, err := s.read()
	s.reportStale(s.current.Load(), s.now())
	s.reload.Unlock()
	if err != nil {
		var fe *fileError
		if errors.As(err, &fe) {
			s.report("outbound TLS CRL reload refused", fe.file, reportKey{file: fe.file, cause: fe.cause.Error()}, s.now())
		}
		s.failures.Add(context.Background(), 1)
		return false, ErrInvalid
	}
	if changed {
		s.callbacksMu.Lock()
		callbacks := slices.Collect(maps.Values(s.callbacks))
		s.callbacksMu.Unlock()
		// A pool can be finishing a first write. Every other pool must
		// still stop accepting requests under the superseded policy.
		var changes sync.WaitGroup
		for _, f := range callbacks {
			changes.Go(f)
		}
		changes.Wait()
	}
	return changed, nil
}

//nolint:contextcheck // File state has its own lifetime outside individual connections.
func (s *Set) read() (bool, error) {
	inputs, sums, err := readFiles(s.files)
	if err != nil || slices.Equal(s.sums, sums) {
		return false, err
	}
	now := s.now()
	next, err := parse(inputs, now)
	if err != nil {
		return false, err
	}
	old := s.current.Load()
	if old != nil {
		for id, l := range old.lists {
			updated := next.lists[id]
			floor := old.numbered[id]
			if updated == nil || updated.compare(l.version) < 0 || updated.number != nil && floor.number != nil && updated.compare(floor) < 0 {
				return false, &fileError{l.source, fmt.Errorf("%w: issuer lost its list or its list moved backwards", ErrInvalid)}
			}
			// A newer unnumbered list can take effect without forgetting the
			// highest numbered list this process already trusted.
			if floor.number != nil && (next.numbered[id].number == nil || next.numbered[id].compare(floor) < 0) {
				next.numbered[id] = floor
			}
		}
	}
	s.sums = sums
	s.current.Store(next)
	for l := range next.superseded {
		if old != nil {
			if _, seen := old.superseded[l]; seen {
				continue
			}
		}
		s.log.Info("outbound TLS CRL superseded", "index", l.index)
	}
	for index, expiry := range next.nextUpdates {
		s.nextUpdate.Record(context.Background(), expiry.Unix(), metric.WithAttributes(attribute.Int("index", index)))
	}
	s.reportStale(next, now)
	return true, nil
}

func (s *Set) reportStale(p *snapshot, now time.Time) {
	for id, l := range p.lists {
		if !now.Before(l.next) {
			s.report("outbound TLS CRL stale", l.source, reportKey{staleIssuer: id}, now)
		}
	}
}

func (s *Set) report(message string, source file, key reportKey, now time.Time) {
	kind := "crl_files"
	if source.issuer {
		kind = "crl_issuer_files"
	}
	s.reportMu.Lock()
	defer s.reportMu.Unlock()
	if last, ok := s.last[key]; ok && now.Sub(last) < time.Hour {
		return
	}
	s.last[key] = now
	s.log.Error(message, "setting", kind, "index", source.index)
}
