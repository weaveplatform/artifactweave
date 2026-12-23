package federated

import (
	"strconv"
	"testing"
	"time"
)

// rfcKey is the shared secret of RFC 4226 Appendix D and RFC 6238
// Appendix B's SHA-1 rows.
var rfcKey = []byte("12345678901234567890")

func TestUnitTOTPVectors(t *testing.T) {
	t.Run("rfc4226_appendix_d", func(t *testing.T) {
		want := []string{"755224", "287082", "359152", "969429", "338314", "254676", "287922", "162583", "399871", "520489"}
		for counter, code := range want {
			if got := hotp(rfcKey, uint64(counter), 6, totpHash); got != code {
				t.Errorf("HOTP(%d) = %s, want %s", counter, got, code)
			}
		}
	})
	t.Run("rfc6238_appendix_b_sha1", func(t *testing.T) {
		for _, v := range []struct {
			unix int64
			code string
		}{
			{59, "94287082"},
			{1111111109, "07081804"},
			{1111111111, "14050471"},
			{1234567890, "89005924"},
			{2000000000, "69279037"},
			{20000000000, "65353130"},
		} {
			step := totpStep(time.Unix(v.unix, 0), totpPeriod)
			if got := hotp(rfcKey, step, 8, totpHash); got != v.code {
				t.Errorf("TOTP(T=%d) = %s, want %s", v.unix, got, v.code)
			}
		}
	})
	t.Run("key_uri", func(t *testing.T) {
		got := otpauthURI(totpIssuer, "alice", "JBSWY3DPEHPK3PXP")
		want := "otpauth://totp/artifactweave:alice?secret=JBSWY3DPEHPK3PXP&issuer=artifactweave&algorithm=SHA1&digits=6&period=30"
		if got != want {
			t.Fatalf("otpauthURI = %s, want %s", got, want)
		}
	})
}

func TestUnitTOTPWindow(t *testing.T) {
	now := time.Unix(1_700_000_010, 0)
	current := totpStep(now, totpPeriod)
	code := func(step uint64) string { return hotp(rfcKey, step, totpDigits, totpHash) }
	for _, d := range []int{-1, 0, 1} {
		t.Run("accepted_"+strconv.Itoa(d), func(t *testing.T) {
			step := uint64(int64(current) + int64(d))
			got, ok := verifyTOTP(rfcKey, code(step), now, totpPeriod, totpWindow)
			if !ok || got != step {
				t.Fatalf("step %+d: ok=%v matched=%d, want %d", d, ok, got, step)
			}
		})
	}
	for _, d := range []int{-2, 2} {
		t.Run("refused_"+strconv.Itoa(d), func(t *testing.T) {
			if _, ok := verifyTOTP(rfcKey, code(uint64(int64(current)+int64(d))), now, totpPeriod, totpWindow); ok {
				t.Fatalf("a code %+d steps away was accepted", d)
			}
		})
	}
	t.Run("malformed", func(t *testing.T) {
		for _, c := range []string{"", "12345", "1234567", "abcdef"} {
			if _, ok := verifyTOTP(rfcKey, c, now, totpPeriod, totpWindow); ok {
				t.Fatalf("%q was accepted", c)
			}
		}
	})
	t.Run("epoch_start", func(t *testing.T) {
		// Step 0 has no earlier step to try; the window must not wrap.
		if _, ok := verifyTOTP(rfcKey, code(0), time.Unix(1, 0), totpPeriod, totpWindow); !ok {
			t.Fatal("step 0 refused at the epoch")
		}
		if totpStep(time.Unix(-5, 0), totpPeriod) != 0 {
			t.Fatal("a time before the epoch must be step 0")
		}
	})
}
