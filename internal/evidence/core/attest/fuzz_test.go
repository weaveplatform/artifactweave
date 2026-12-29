package attest_test

import (
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// seeds are documents near each rule of the parsers.
var seeds = []string{
	``, `{}`, `[]`, `null`, `"x"`, `{"a":1}{"b":2}`, `{"a":{"a":{"a":[[[{"a":1,"a":2}]]]}}}`,
	`{"payloadType":"application/vnd.in-toto+json","payload":"e30","signatures":[{"keyid":"k","sig":"AQ=="}]}`,
	`{"payloadType":"application/vnd.in-toto+json","payload":"e30=","signatures":[{"sig":"-_"}]}`,
	`{"payloadType":"application/vnd.in-toto+json","Payload":"e30","signatures":[null]}`,
	`{"payloadType":"application/vnd.in-toto+json","payload":"e30","signatures":{}}`,
	statementJSON,
	`{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sha256":null}}],"predicateType":"t","predicate":{}}`,
	`{"_type":"https://in-toto.io/Statement/v1","subject":[null],"predicateType":"\u00e9","predicate":[]}`,
	`{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"a":"b"}}],"predicateType":"t","predicate":{},` +
		`"createdAt":1,"attachments":[{"name":1}]}`,
	"{\"\xff\":1,\"\xfe\":2}",
}

func FuzzParseEnvelope(f *testing.F) {
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		env, err := attest.ParseEnvelope(raw)
		if err != nil {
			if !errors.Is(err, kernel.ErrInvalid) {
				t.Fatalf("error %v does not match kernel.ErrInvalid", err)
			}
			return
		}
		if env.PayloadType != attest.PayloadType || len(env.Payload) == 0 || len(env.Signatures) == 0 {
			t.Fatalf("accepted an envelope without a payload type, payload or signature: %+v", env)
		}
		for _, s := range env.Signatures {
			if len(s.Sig) == 0 {
				t.Fatalf("accepted an empty signature: %+v", env)
			}
		}
	})
}

func FuzzParseStatement(f *testing.F) {
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		st, err := attest.ParseStatement(raw)
		if err != nil {
			if !errors.Is(err, kernel.ErrInvalid) {
				t.Fatalf("error %v does not match kernel.ErrInvalid", err)
			}
			return
		}
		if len(st.Subject) != 1 || len(st.Subject[0].Digest) == 0 || st.PredicateType == "" || len(st.Predicate) == 0 {
			t.Fatalf("accepted a statement without one subject, a digest, a predicate type or a predicate: %+v", st)
		}
	})
}
