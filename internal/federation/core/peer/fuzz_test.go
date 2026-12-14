package peer

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func FuzzStructuredFields(f *testing.F) {
	for _, input := range []string{
		` a=1, b=?0, c, d=tok/x:y;p=-2, e=:AQI=:, f=("s\"q\\" 3);q, a=2`,
		`("a");x=1`, `"x"`, `("x") y`, `("x";=)`, `("s\"q\\" 3);q`,
		rfcInput, rfcSignature, ContentDigest([]byte("x")),
		`a="x`, `a=:AAAA`, `a=1234567890123456`, `a=1.5`,
	} {
		f.Add(input)
	}
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 4<<10 {
			return
		}
		list, err := parseInnerList(input)
		if err == nil {
			checkListRoundTrip(t, list)
		} else if !errors.Is(err, errStructured) {
			t.Fatal("inner list refusal did not wrap errStructured")
		}
		dict, err := parseDictionary(input)
		if err != nil {
			if !errors.Is(err, errStructured) {
				t.Fatal("dictionary refusal did not wrap errStructured")
			}
			return
		}
		for _, m := range dict {
			switch v := m.value.(type) {
			case innerList:
				checkListRoundTrip(t, v)
			case item:
				checkItemRoundTrip(t, v)
			default:
				t.Fatalf("unexpected dictionary value type %T", v)
			}
		}
	})
}

func checkListRoundTrip(t *testing.T, list innerList) {
	t.Helper()
	var first, second strings.Builder
	serializeInnerList(&first, list)
	again, err := parseInnerList(first.String())
	if err != nil || !reflect.DeepEqual(again, list) {
		t.Fatal("serialized inner list did not parse to the same value")
	}
	serializeInnerList(&second, again)
	if first.String() != second.String() {
		t.Fatal("inner-list serialization changed after reparsing")
	}
}

func checkItemRoundTrip(t *testing.T, original item) {
	t.Helper()
	var first, second strings.Builder
	serializeItem(&first, original)
	p := sfParser{s: first.String()}
	again, err := p.item()
	if err != nil || !p.done() || !reflect.DeepEqual(again, original) {
		t.Fatal("serialized item did not parse to the same value")
	}
	serializeItem(&second, again)
	if first.String() != second.String() {
		t.Fatal("item serialization changed after reparsing")
	}
}

func FuzzParseSignature(f *testing.F) {
	pub, _ := rfcKey(f)
	const good = `peer=("@method");created=1;keyid="k";alg="ed25519";nonce="n";tag="t";expires=2;other=?1`
	const value = "peer=:AAAA:"
	for _, seed := range [][2]string{
		{rfcInput, rfcSignature},
		{good, value},
		{"", value},
		{good, ""},
		{good + `, b=("@method")`, value + ", b=:AAAA:"},
		{good, "other=:AAAA:"},
		{`peer="x"`, value},
		{good, `peer="x"`},
		{"peer=(method)", value},
		{`peer=("x";sf)`, value},
		{`peer=();created="1"`, value},
		{"peer=();keyid=1", value},
		{"peer=(", value},
	} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, signatureInput, signature string) {
		if len(signatureInput) > 4<<10 || len(signature) > 4<<10 {
			return
		}
		h := http.Header{}
		if signatureInput != "" {
			h.Set(HeaderSignatureInput, signatureInput)
		}
		if signature != "" {
			h.Set(HeaderSignature, signature)
		}
		parsed, err := ParseSignature(h)
		rfc := signatureInput == rfcInput && signature == rfcSignature
		if err != nil {
			if rfc || !errors.Is(err, ErrUnsigned) {
				t.Fatal("unexpected signature parse refusal")
			}
			return
		}
		if err := parsed.Verify(rfcRequest(), pub); err != nil && (rfc || !errors.Is(err, ErrBadSignature)) {
			t.Fatal("unexpected signature verification refusal")
		}
		var in, sig strings.Builder
		serializeInnerList(&in, parsed.list)
		serializeBare(&sig, parsed.value)
		h.Set(HeaderSignatureInput, parsed.Label+"="+in.String())
		h.Set(HeaderSignature, parsed.Label+"="+sig.String())
		if again, err := ParseSignature(h); err != nil || !reflect.DeepEqual(again, parsed) {
			t.Fatal("serialized signature did not parse to the same value")
		}
	})
}

func FuzzContentDigest(f *testing.F) {
	body := []byte(`{"hello": "world"}`)
	const want = "sha-256=:X48E9qOokqqrvdts8nOJRJN3OWDUoyWxBf7kbu9DBPE=:"
	const sha512Field = "sha-512=:WZDPaVn/7XgHaAy8pmojAkGWoRx2UFChF41A2svX+TaPm+AbwAgBWnrIiYllu7BNNyealdVLvRwEmTHWXvJwew==:"
	for _, value := range []string{
		want, want + ", " + sha512Field + ", md5=:AA==:", ContentDigest([]byte("other")),
		sha512Field, want + ", sha-512=:AA==:", `sha-256="x"`, "sha-256=", "sha-512=:AA==:", "sha-256=:AA==:",
	} {
		f.Add(value, body)
	}
	f.Fuzz(func(t *testing.T, value string, content []byte) {
		if len(value) > 4<<10 || len(content) > 4<<10 {
			return
		}
		if err := CheckContentDigest(ContentDigest(content), content); err != nil {
			t.Fatal("a freshly computed content digest failed verification")
		}
		checkErr := CheckContentDigest(value, content)
		if checkErr != nil && !errors.Is(checkErr, ErrDigest) {
			t.Fatal("unexpected content-digest verification error")
		}
		got, err := DigestSHA256(value)
		if err != nil && !errors.Is(err, ErrDigest) {
			t.Fatal("unexpected SHA-256 extraction error")
		}
		wantSum := sha256.Sum256(content)
		if checkErr == nil && (err != nil || !bytes.Equal(got, wantSum[:])) {
			t.Fatal("accepted digest did not contain the content's SHA-256")
		}
	})
}

func FuzzParseVersion(f *testing.F) {
	for _, s := range []string{
		"1.2", "01.002", "1.12", "2.0", "1", "1.", ".1", "-1.0", "+1.0", "1.-1", "1.2.3",
		"9999999999.0", "", "a.b", "1.0.0", "1234567890.0", "999999999.999999999",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		v, err := ParseVersion(s)
		if err != nil {
			if !errors.Is(err, ErrVersion) {
				t.Fatal("unexpected version parse error")
			}
			return
		}
		if v.Major < 0 || v.Major > 999999999 || v.Minor < 0 || v.Minor > 999999999 {
			t.Fatal("parsed version outside the nine-digit bounds")
		}
		if again, err := ParseVersion(v.String()); err != nil || again != v {
			t.Fatal("serialized version did not parse to the same value")
		}
	})
}
