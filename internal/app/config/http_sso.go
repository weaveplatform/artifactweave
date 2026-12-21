package config

import (
	"fmt"
	"net/netip"
	"strings"
)

// HTTPSSO holds the process-level policy of trusted-proxy HTTP single sign-on.
// The administrator-editable settings (header name, auto-create, ...) are
// stored through the Access API; the proxies trusted to assert the user are
// deliberately not: an API-managed trust list would let a stolen admin token
// trust the whole internet. 7.x has no such setting (JFrog only advises that
// Artifactory be "explicitly and exclusively bound to the reverse proxy
// co-located on the same machine"), which a process that listens on a network
// port cannot enforce, so this is an artifactweave choice [I].
type HTTPSSO struct {
	// TrustedProxies are CIDR prefixes (or bare addresses) of the TCP peers
	// trusted to assert the HTTP SSO user, as written. Empty trusts no peer.
	// ParsedTrustedProxies is the normalised form; the stored strings are
	// never rewritten, so config validate prints what the operator wrote.
	TrustedProxies []string `yaml:"trusted_proxies"`
}

func (h *HTTPSSO) set(sub, key, value string) error {
	if sub != "trusted_proxies" {
		return fmt.Errorf("%w: %q", ErrUnknownKey, key)
	}
	h.TrustedProxies = nil
	for entry := range strings.SplitSeq(value, ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			h.TrustedProxies = append(h.TrustedProxies, entry)
		}
	}
	return nil
}

func (h HTTPSSO) validate() []error {
	_, errs := normaliseProxies(h.TrustedProxies)
	return errs
}

// ParsedTrustedProxies returns the trusted prefixes normalised: masked, with
// bare addresses as /32 or /128 and IPv4-mapped IPv6 prefixes as IPv4, in the
// order given. Validation has already refused anything that does not parse,
// so a Config that loaded never loses an entry here.
func (h HTTPSSO) ParsedTrustedProxies() []netip.Prefix {
	out, _ := normaliseProxies(h.TrustedProxies)
	return out
}

// normaliseProxies parses and normalises every entry, reporting each refused
// one. A peer's address is compared after Unmap, so the form a prefix was
// written in must not matter: ::ffff:10.0.0.0/104 and 10.0.0.0/8 are one rule.
func normaliseProxies(entries []string) ([]netip.Prefix, []error) {
	var (
		out  []netip.Prefix
		errs []error
		seen = map[netip.Prefix]string{}
	)
	for _, entry := range entries {
		p, err := normaliseProxy(entry)
		if err != nil {
			errs = append(errs, fmt.Errorf("%w: http_sso.trusted_proxies entry %q %w", ErrInvalidValue, entry, err))
			continue
		}
		if first, dup := seen[p]; dup {
			errs = append(errs, fmt.Errorf("%w: http_sso.trusted_proxies entry %q repeats %q (both are %s)",
				ErrInvalidValue, entry, first, p))
			continue
		}
		seen[p] = entry
		out = append(out, p)
	}
	return out, errs
}

type proxyRefusal string

func (r proxyRefusal) Error() string { return string(r) }

func normaliseProxy(entry string) (netip.Prefix, error) {
	var p netip.Prefix
	if strings.Contains(entry, "/") {
		var err error
		if p, err = netip.ParsePrefix(entry); err != nil {
			return p, proxyRefusal("is not a CIDR prefix or an address")
		}
	} else {
		addr, err := netip.ParseAddr(entry)
		if err != nil {
			return p, proxyRefusal("is not a CIDR prefix or an address")
		}
		if addr.Zone() != "" {
			return p, proxyRefusal("must not have a zone")
		}
		p = netip.PrefixFrom(addr, addr.BitLen())
	}
	if p.Addr().Zone() != "" {
		return p, proxyRefusal("must not have a zone")
	}
	if p.Addr().Is4In6() {
		// A peer's address is unmapped before it is compared, so a mapped
		// prefix is the IPv4 prefix 96 bits shorter. One shorter than /96
		// would span addresses outside the mapped range, which no IPv4
		// prefix can express.
		if p.Bits() < 96 {
			return p, proxyRefusal("is an IPv4-mapped prefix shorter than /96, which spans more than the mapped range")
		}
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
	}
	p = p.Masked()
	if p.Bits() == 0 {
		return p, proxyRefusal("matches every address; list the proxies, not the internet")
	}
	return p, nil
}
