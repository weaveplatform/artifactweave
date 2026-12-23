package federated

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // G505: RFC 6238 HMAC-SHA-1, required by authenticator apps; HMAC is not affected by SHA-1 collisions
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"hash"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The TOTP parameters research 44 records (XR-19, XR-20): the Key URI
// format's defaults, the only ones Google Authenticator, the authenticator
// 7.x supports, reads. otpauthURI states them, so changing one here without
// the URI would enrol authenticators that compute other codes.
const (
	totpDigits = 6
	totpPeriod = 30 * time.Second
	// totpWindow is the steps accepted on each side of the current one:
	// RFC 6238 § 5.2 allows one step of network delay.
	totpWindow = 1
	// totpSecretBytes is RFC 4226 § 4's recommended 160-bit key.
	totpSecretBytes = 20
	// totpIssuer names artifactweave in the authenticator; 7.x's default
	// application-name "JFrog Platform" would name another product.
	totpIssuer = "artifactweave"
)

var totpHash = sha1.New //nolint:gosec // G401: RFC 6238 HMAC-SHA-1, required by authenticator apps; HMAC is not affected by SHA-1 collisions

// totpEncoding is the base32 alphabet authenticators read, unpadded.
var totpEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// hotp is RFC 4226 § 5.3: HMAC over the big-endian counter, dynamic
// truncation, then the low digits, zero-padded.
func hotp(key []byte, counter uint64, digits int, h func() hash.Hash) string {
	mac := hmac.New(h, key)
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	code := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	s := strconv.FormatUint(uint64(code%mod), 10)
	return strings.Repeat("0", digits-len(s)) + s
}

// totpStep is RFC 6238 § 4.2's T: whole periods since the Unix epoch.
func totpStep(t time.Time, period time.Duration) uint64 {
	secs, per := t.Unix(), int64(period/time.Second)
	if secs < 0 || per <= 0 {
		return 0
	}
	return uint64(secs / per) //nolint:gosec // G115: secs and per are positive, checked above
}

// verifyTOTP reports whether code is the TOTP for a step within window steps
// of now's, and which step it matched. Every candidate is compared in
// constant time, and the loop never stops early, so the time a refusal takes
// does not tell how close a guess came.
func verifyTOTP(key []byte, code string, now time.Time, period time.Duration, window int) (uint64, bool) {
	current := totpStep(now, period)
	var matched uint64
	found := 0
	for d := -window; d <= window; d++ {
		if d < 0 && current < uint64(-d) {
			continue
		}
		step := uint64(int64(current) + int64(d)) //nolint:gosec // G115: current is a Unix step and d at most the window
		want := hotp(key, step, totpDigits, totpHash)
		eq := subtle.ConstantTimeCompare([]byte(want), []byte(code))
		// The first match keeps its step; a later one cannot change it, and
		// two steps cannot share a code without a 10^-6 collision anyway.
		if eq == 1 && found == 0 {
			matched = step
		}
		found |= eq
	}
	return matched, found == 1
}

// newTOTPSecret is a fresh random key.
func newTOTPSecret() []byte {
	b := make([]byte, totpSecretBytes)
	_, _ = rand.Read(b)
	return b
}

// otpauthURI is the Key URI an authenticator imports, with its parameters in
// the order research 44 records (XR-19). The label is issuer:account,
// path-escaped; the parameters repeat the constants above.
func otpauthURI(issuer, account, secret string) string {
	return "otpauth://totp/" + url.PathEscape(issuer) + ":" + url.PathEscape(account) +
		"?secret=" + url.QueryEscape(secret) + "&issuer=" + url.QueryEscape(issuer) +
		"&algorithm=SHA1&digits=" + strconv.Itoa(totpDigits) + "&period=" + strconv.Itoa(int(totpPeriod/time.Second))
}
