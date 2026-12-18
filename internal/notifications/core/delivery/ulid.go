package delivery

import (
	"crypto/sha256"
	"math/big"
	"time"
)

// crockford is the ULID alphabet.
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// EventID is a ULID, the troubleshooting example's id format [D], whose
// time is the event's and whose random part is drawn from key, the event's
// delivery key, so every retry and every restart names the event alike.
func EventID(at time.Time, key string) string {
	var b [16]byte
	ms := uint64(max(at.UnixMilli(), 0)) //nolint:gosec // clamped to zero above
	for i := range 6 {
		b[i] = byte(ms >> (40 - 8*i) & 0xff) //nolint:gosec // masked to one byte
	}
	digest := sha256.Sum256([]byte(key))
	copy(b[6:], digest[:10])
	n := new(big.Int).SetBytes(b[:])
	thirtyTwo, digit := big.NewInt(32), new(big.Int)
	out := make([]byte, 26)
	for i := len(out) - 1; i >= 0; i-- {
		n.DivMod(n, thirtyTwo, digit)
		out[i] = crockford[digit.Int64()]
	}
	return string(out)
}
