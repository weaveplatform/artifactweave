package pypihttp

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestUnitProvenanceValidation(t *testing.T) {
	validate := func(doc string) error {
		return validateProvenance(context.Background(), strings.NewReader(doc), int64(len(doc)))
	}
	for _, doc := range []string{`{"attestation_bundles":[]}`, `{"version":1,"attestation_bundles":[{}],"future":true}`} {
		if err := validate(doc); err != nil {
			t.Fatalf("refused %s: %v", doc, err)
		}
	}
	for _, doc := range []string{
		"", "null", "[]", "{}", `{"attestation_bundles":null}`, `{"attestation_bundles":{}}`,
		`{"attestation_bundles":[]} trailing`, "<!DOCTYPE html><html></html>",
	} {
		if validate(doc) == nil {
			t.Fatalf("admitted %q", doc)
		}
	}
	// A length the upstream did not declare is found by reading, and a
	// declared one refused unread.
	over := append([]byte(`{"attestation_bundles":[]}`), bytes.Repeat([]byte(" "), provenanceLimit)...)
	if validateProvenance(context.Background(), bytes.NewReader(over), -1) == nil {
		t.Fatal("admitted a document over the bound")
	}
	if validateProvenance(context.Background(), strings.NewReader(`{"attestation_bundles":[]}`), provenanceLimit+1) == nil {
		t.Fatal("admitted a declared length over the bound")
	}
	if validateProvenance(context.Background(), readSeeker{iotest.ErrReader(io.ErrUnexpectedEOF)}, 1) == nil {
		t.Fatal("read error ignored")
	}
}

type readSeeker struct{ io.Reader }

func (readSeeker) Seek(int64, int) (int64, error) { return 0, nil }

// The policy path of a file whose upstream URL gives no item path is the
// file's own, as its download checks it.
func TestUnitProvenancePolicyPath(t *testing.T) {
	for target, want := range map[string]string{
		"https://files.example/packages/a/b.whl": "packages/a/b.whl",
		// Captured on 7.184.0: pypi.org's files are cached without the
		// packages/ their URL starts with, and another upstream's at the
		// whole path.
		"https://files.pythonhosted.org/packages/56/43/ab/b.whl": "56/43/ab/b.whl",
		"https://files.example/files/ab/demo-1.0.0.tar.gz":       "files/ab/demo-1.0.0.tar.gz",
		"https://files.example":                                  "",
		"https://files.example/a//b.whl":                         "",
		"https://%":                                              "",
	} {
		if got := filePolicyPath(remoteFile{target: target}); got != want {
			t.Errorf("%s: %q, want %q", target, got, want)
		}
	}
}
