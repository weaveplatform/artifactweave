package pypihttp

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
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

// A file's policy paths are its upstream URL's, the first for includes and
// excludes and the rest for excludes alone; a URL that gives no item path
// leaves the read's own.
func TestUnitRemoteFilePolicyPaths(t *testing.T) {
	own := source.Resource{PolicyPath: "demo/1.0/b.whl"}
	hosted := remoteFile{target: "https://files.pythonhosted.org/packages/56/43/ab/b.whl"}.judged(own)
	if hosted.PolicyPath != "56/43/ab/b.whl" || !slices.Equal(hosted.ExcludePaths, []string{"packages/56/43/ab/b.whl"}) {
		t.Errorf("pypi.org: %q %q", hosted.PolicyPath, hosted.ExcludePaths)
	}
	c := repo.Config{Key: "pypi", Class: repo.Remote}
	for _, pattern := range []string{"packages/**", "packages/56/43/**", "56/43/**"} {
		c.ExcludesPattern = &pattern
		if hosted.CheckPolicy(c, "demo/1.0/b.whl") == nil {
			t.Errorf("exclude %s admits the file", pattern)
		}
	}
	c.ExcludesPattern, c.IncludesPattern = nil, new("packages/**")
	if hosted.CheckPolicy(c, "demo/1.0/b.whl") == nil {
		t.Error("an include of pypi.org's own path admits the file")
	}
	c.IncludesPattern = new("56/**")
	if err := hosted.CheckPolicy(c, "demo/1.0/b.whl"); err != nil {
		t.Error(err)
	}
	if none := (remoteFile{target: "https://%"}).judged(own); none.PolicyPath != own.PolicyPath || none.ExcludePaths != nil {
		t.Errorf("no item path: %q %q", none.PolicyPath, none.ExcludePaths)
	}
}
