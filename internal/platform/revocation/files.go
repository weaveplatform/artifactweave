package revocation

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"time"
)

type file struct {
	path   string
	index  int
	issuer bool
}

type fileError struct {
	file
	cause error
}

func (e *fileError) Error() string { return fmt.Sprintf("%s: %v", e.path, e.cause) }
func (e *fileError) Unwrap() error { return ErrInvalid }

type input struct {
	file
	data []byte
}

func readFiles(files []file) ([]input, [][sha256.Size]byte, error) {
	inputs := make([]input, 0, len(files))
	sums := make([][sha256.Size]byte, 0, len(files))
	for _, f := range files {
		data, err := os.ReadFile(f.path) //nolint:gosec // Operator-selected local trust material.
		if err != nil {
			return nil, nil, &fileError{f, err}
		}
		inputs = append(inputs, input{f, data})
		sums = append(sums, sha256.Sum256(data))
	}
	return inputs, sums, nil
}

func blocks(in input, consume func([]byte) error) error {
	data := bytes.TrimSpace(in.data)
	if !bytes.HasPrefix(data, []byte("-----BEGIN ")) {
		return consume(in.data)
	}
	kind := "X509 CRL"
	if in.issuer {
		kind = "CERTIFICATE"
	}
	start := []byte("-----BEGIN " + kind + "-----")
	for len(data) > 0 {
		if !bytes.HasPrefix(data, start) {
			return fmt.Errorf("%w: unexpected PEM block", ErrInvalid)
		}
		// pem.Decode scans past broken blocks. Isolate each block so an invalid
		// entry cannot silently disappear beside a valid certificate or list.
		end := []byte("-----END " + kind + "-----")
		i := bytes.Index(data, end)
		if i < len(start) || bytes.Contains(data[len(start):i], []byte("-----BEGIN ")) {
			return fmt.Errorf("%w: invalid PEM block", ErrInvalid)
		}
		block, _ := pem.Decode(data[:i+len(end)])
		if block == nil {
			return fmt.Errorf("%w: invalid PEM block", ErrInvalid)
		}
		if err := consume(block.Bytes); err != nil {
			return err
		}
		data = bytes.TrimSpace(data[i+len(end):])
	}
	return nil
}

type (
	issuerID struct{ name, key string }
	version  struct {
		number *big.Int
		this   time.Time
	}
	list struct {
		version
		source  file
		digest  [sha256.Size]byte
		next    time.Time
		revoked map[string]struct{}
	}
)

type snapshot struct {
	lists       map[issuerID]*list
	numbered    map[issuerID]version
	names       map[string]bool
	nextUpdates map[int]time.Time
	superseded  map[supersededList]struct{}
}

type supersededList struct {
	index  int
	digest [sha256.Size]byte
}

func (l version) compare(other version) int {
	if l.number != nil && other.number != nil {
		if n := l.number.Cmp(other.number); n != 0 {
			return n
		}
	}
	return l.this.Compare(other.this)
}

type issuer struct {
	cert   *x509.Certificate
	source file
}

func parse(inputs []input, now time.Time) (*snapshot, error) {
	s := &snapshot{
		lists:       make(map[issuerID]*list),
		numbered:    make(map[issuerID]version),
		names:       make(map[string]bool),
		nextUpdates: make(map[int]time.Time),
		superseded:  make(map[supersededList]struct{}),
	}
	issuers := make(map[string][]issuer)
	for _, in := range inputs {
		if in.issuer {
			err := blocks(in, func(data []byte) error {
				cert, err := x509.ParseCertificate(data)
				if err != nil || !cert.BasicConstraintsValid || !cert.IsCA {
					return fmt.Errorf("%w: invalid issuer CA certificate", ErrInvalid)
				}
				name := string(cert.RawSubject)
				issuers[name] = append(issuers[name], issuer{cert, in.file})
				s.names[name] = true
				return nil
			})
			if err != nil {
				return nil, &fileError{in.file, err}
			}
		}
	}
	candidates := make(map[issuerID][]*list)
	signed := make(map[*x509.Certificate]bool)
	for _, in := range inputs {
		if in.issuer {
			continue
		}
		err := blocks(in, func(data []byte) error {
			crl, err := x509.ParseRevocationList(data)
			if err != nil || !bytes.Equal(crl.Raw, data) {
				return fmt.Errorf("%w: invalid CRL encoding", ErrInvalid)
			}
			l, err := indexList(crl, in.file, now)
			if err != nil {
				return err
			}
			name := string(crl.RawIssuer)
			verified := false
			for _, iss := range issuers[name] {
				if crl.CheckSignatureFrom(iss.cert) != nil {
					continue
				}
				id := issuerID{name, string(iss.cert.RawSubjectPublicKeyInfo)}
				signed[iss.cert] = true
				if !verified {
					candidates[id] = append(candidates[id], l)
				}
				verified = true
			}
			if !verified {
				return fmt.Errorf("%w: no configured issuer verifies this CRL", ErrInvalid)
			}
			return nil
		})
		if err != nil {
			return nil, &fileError{in.file, err}
		}
	}
	for _, group := range issuers {
		for _, iss := range group {
			if !signed[iss.cert] {
				return nil, &fileError{iss.source, fmt.Errorf("%w: issuer has no signed list", ErrInvalid)}
			}
		}
	}
	for id, group := range candidates {
		s.choose(id, group)
	}
	return s, nil
}

func (s *snapshot) choose(id issuerID, candidates []*list) {
	// Select the highest-numbered list before comparing issue times with
	// unnumbered lists, so their order in a PEM bundle cannot affect the result.
	var newestNumbered, newestUnnumbered *list
	for _, l := range candidates {
		latest := &newestNumbered
		if l.number == nil {
			latest = &newestUnnumbered
		}
		if *latest == nil || l.compare((*latest).version) > 0 {
			*latest = l
		}
		// A bundle has one metric series; its earliest expiry gives an
		// operator enough warning for every list in that file.
		if expiry := s.nextUpdates[l.source.index]; expiry.IsZero() || l.next.Before(expiry) {
			s.nextUpdates[l.source.index] = l.next
		}
	}
	best := newestNumbered
	if best == nil || newestUnnumbered != nil && newestUnnumbered.compare(best.version) > 0 {
		best = newestUnnumbered
	}
	s.lists[id] = best
	if newestNumbered != nil {
		s.numbered[id] = newestNumbered.version
	}
	for _, l := range candidates {
		if l != best {
			s.superseded[supersededList{l.source.index, l.digest}] = struct{}{}
		}
	}
}

func indexList(crl *x509.RevocationList, f file, now time.Time) (*list, error) {
	if crl.NextUpdate.IsZero() || !crl.NextUpdate.After(crl.ThisUpdate) || crl.ThisUpdate.After(now.Add(5*time.Minute)) {
		return nil, fmt.Errorf("%w: invalid CRL validity period", ErrInvalid)
	}
	for _, ext := range crl.Extensions {
		switch ext.Id.String() {
		case "2.5.29.27", "2.5.29.28":
			return nil, fmt.Errorf("%w: delta or partitioned CRL", ErrInvalid)
		case "2.5.29.20", "2.5.29.35":
		default:
			if ext.Critical {
				return nil, fmt.Errorf("%w: unsupported critical CRL extension", ErrInvalid)
			}
		}
	}
	l := &list{
		source:  f,
		digest:  sha256.Sum256(crl.Raw),
		version: version{crl.Number, crl.ThisUpdate},
		next:    crl.NextUpdate,
		revoked: make(map[string]struct{}, len(crl.RevokedCertificateEntries)),
	}
	for _, entry := range crl.RevokedCertificateEntries {
		for _, ext := range entry.Extensions {
			if ext.Critical || ext.Id.String() == "2.5.29.29" {
				return nil, fmt.Errorf("%w: indirect or unsupported CRL entry", ErrInvalid)
			}
		}
		l.revoked[entry.SerialNumber.String()] = struct{}{}
	}
	return l, nil
}
