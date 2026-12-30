package service_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// pages is a reader that answers Search one record a page.
type pages struct {
	evidenceapi.Reader
	records []evidenceapi.Evidence
	err     error
	asked   []evidenceapi.Query
}

func (p *pages) Search(_ context.Context, q evidenceapi.Query, page kernel.Page) ([]evidenceapi.Match, string, error) {
	p.asked = append(p.asked, q)
	if p.err != nil {
		return nil, "", p.err
	}
	at := 0
	if page.After != "" {
		at = int(page.After[0] - '0')
	}
	next := ""
	if at+1 < len(p.records) {
		next = string(rune('0' + at + 1))
	}
	return []evidenceapi.Match{{Evidence: p.records[at]}}, next, nil
}

// TestUnitBySubject: the read answers for the file's content as it is, in
// the repository that stores it, and tells an unknown repository and a
// caller without Read from an empty list.
func TestUnitBySubject(t *testing.T) {
	w := newWorld(t)
	w.files.invalid["libs-local/org"] = true
	w.files.located["virt/gone.bin"] = artifactsapi.EvidenceSubject{Repository: "deleted", Path: "gone.bin"}
	created, err := w.create(alice(), "libs-local", subjectPath, w.signed())
	if err != nil {
		t.Fatal(err)
	}
	other, err := w.create(alice(), "libs-local", subjectPath, w.envelope([]byte(
		`{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sha256":"`+sha("content")+
			`"}}],"predicateType":"https://example.test/approval/v1","predicate":{}}`), "signer", ""))
	if err != nil {
		t.Fatal(err)
	}
	nothing := as("carol")
	reader := as("bob", grant{accessapi.ResourceArtifact, "libs-local", "", read})
	anonymous := accessapi.WithCaller(context.Background(), kernel.Principal{Name: "anonymous", Anonymous: true}, decider())

	for _, tc := range []struct {
		name       string
		ctx        context.Context //nolint:containedctx // a table of callers
		repo, path string
		query      service.SubjectQuery
		want       []string
	}{
		{"the subject", reader, "libs-local", "/" + subjectPath, service.SubjectQuery{}, []string{created.ID, other.ID}},
		{"one category", reader, "libs-local", subjectPath, service.SubjectQuery{PredicateCategories: []string{"Workflow"}}, []string{created.ID}},
		{"a category nothing has", reader, "libs-local", subjectPath, service.SubjectQuery{PredicateCategories: []string{"Other"}}, nil},
		{"through the virtual repository", reader, "virt", subjectPath, service.SubjectQuery{IncludeRevoked: true}, []string{created.ID, other.ID}},
		{"a missing file", reader, "libs-local", "none.bin", service.SubjectQuery{}, nil},
		{"a folder", reader, "libs-local", "org", service.SubjectQuery{}, nil},
		{"a virtual's missing file", reader, "virt", "none.bin", service.SubjectQuery{}, nil},
		{"a virtual's unreadable file", nothing, "virt", subjectPath, service.SubjectQuery{}, nil},
		{"a virtual's file in a member that is gone", reader, "virt", "gone.bin", service.SubjectQuery{}, nil},
		{"a file a remote repository has not cached", as("uma", grant{accessapi.ResourceArtifact, "up", "", read}), "up", subjectPath, service.SubjectQuery{}, nil},
	} {
		got, err := w.svc.BySubject(tc.ctx, tc.repo, tc.path, tc.query)
		var ids []string
		for _, e := range got {
			ids = append(ids, e.ID)
		}
		// Both were created at the clock's one time, so they are in id order.
		want := append([]string(nil), tc.want...)
		if len(want) == 2 && want[0] > want[1] {
			want[0], want[1] = want[1], want[0]
		}
		if err != nil || !reflect.DeepEqual(ids, want) {
			t.Errorf("%s: %v, %v; want %v", tc.name, ids, err, want)
		}
	}

	// Overwritten: the earlier content's evidence is not the file's.
	w.file("libs-local", subjectPath, "newer content")
	if got, err := w.svc.BySubject(reader, "libs-local", subjectPath, service.SubjectQuery{}); err != nil || len(got) != 0 {
		t.Errorf("after an overwrite: %v, %v; want none", got, err)
	}
	w.file("libs-local", subjectPath, "content")

	_, err = w.svc.BySubject(reader, "nowhere", subjectPath, service.SubjectQuery{})
	wantRefusal(t, "an unknown repository", err, 404, "Repository nowhere not found")
	for _, p := range []string{subjectPath, "none.bin"} {
		_, err = w.svc.BySubject(nothing, "libs-local", p, service.SubjectQuery{})
		wantRefusal(t, "no read on "+p, err, 403, "Forbidden")
	}
	_, err = w.svc.BySubject(anonymous, "libs-local", subjectPath, service.SubjectQuery{})
	wantRefusal(t, "anonymous", err, 401, "")
	if _, err = w.svc.BySubject(context.Background(), "libs-local", subjectPath, service.SubjectQuery{}); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("no principal: %v", err)
	}
	for _, call := range []string{"subject", "locate"} {
		w.files.fail = map[string]error{call: errBoom}
		for _, key := range []string{"libs-local", "virt"} {
			if _, err = w.svc.BySubject(reader, key, subjectPath, service.SubjectQuery{}); (call == "subject") == (key == "libs-local") && !errors.Is(err, errBoom) {
				t.Errorf("a failing %s read in %s: %v", call, key, err)
			}
		}
	}
	w.files.fail = map[string]error{}

	// Every page of the reader is read, with the file's digest in the query.
	paged := &pages{records: []evidenceapi.Evidence{{ID: "a"}, {ID: "b"}, {ID: "c"}}}
	w.svc.Reader = paged
	got, err := w.svc.BySubject(reader, "libs-local", subjectPath, service.SubjectQuery{})
	if err != nil || len(got) != 3 || len(paged.asked) != 3 || paged.asked[0].SHA256 != sha("content") ||
		paged.asked[0].Repository != "libs-local" || paged.asked[0].Path != subjectPath {
		t.Errorf("paged read: %v, %v after %d searches of %+v", got, err, len(paged.asked), paged.asked)
	}
	paged.err = errBoom
	if _, err = w.svc.BySubject(reader, "libs-local", subjectPath, service.SubjectQuery{}); !errors.Is(err, errBoom) {
		t.Errorf("a failing reader: %v", err)
	}
}
