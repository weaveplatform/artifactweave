package evidence_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	entityBase = base + "/entity/"
	// sbomDigest is the subject digest of a statement about the entity
	// sbom app-1, sbomID the content of its placeholder.
	sbomDigest = `{"sbom":"app-1"}`
	sbomID     = "app-1"
)

// sbomPath is where the placeholder of sbom app-1 lies in its repository.
var sbomPath = register.EntityPath("sbom", sbomID)

// entityRepos are the repositories entityWorld adds, one for each scope
// whose key the scope gives.
var entityRepos = []string{"sbom-entity", "p1-sbom-entity", "shop-sbom-entity"}

// address is an entity as a request names it: its type and id, and the
// query that gives its scope.
type address struct{ path, query string }

func (a address) url() string { return entityBase + a.path + a.query }

// evidence is the path that revokes the evidence called name.
func (a address) evidence(name string) string { return entityBase + a.path + "/" + name + a.query }

// entityWorld is newFileWorld with the generic repositories entityRepos.
func entityWorld(t *testing.T, st harness.Store) *fileWorld {
	t.Helper()
	w := newFileWorld(t, st)
	for _, key := range entityRepos {
		w.repository(key, repo.Generic)
	}
	return w
}

// repository adds a local repository of a package type.
func (w *fileWorld) repository(key string, packageType repo.PackageType) {
	w.t.Helper()
	c := repo.Config{Key: key, Class: repo.Local, PackageType: packageType}
	if err := w.store.Repos().Create(w.t.Context(), *repo.Defaults(&c)); err != nil {
		w.t.Fatal(err)
	}
}

// entityEnvelope is an envelope the trusted key signed whose statement's
// subject digest is the JSON object digest. The note tells one document
// from another.
func (w *fileWorld) entityEnvelope(digest, note string) string {
	payload := []byte(`{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":` + digest +
		`}],"predicateType":"` + slsaType + `","predicate":{"note":"` + note + `"}}`)
	return envelopeOf(payload, "", w.sign(payload, "signer"))
}

// posted posts body to target as user and returns the 201's record.
func (w *fileWorld) posted(user, target, body string) map[string]any {
	w.t.Helper()
	return decoded(w.t, w.must(w.send(http.MethodPost, target, user, body), http.StatusCreated))
}

// lists is the ids of the evidence that a read of target answers user.
func (w *fileWorld) lists(user, target string) []string {
	w.t.Helper()
	list, _ := w.page(user, target)
	return idsIn(w.t, list)
}

// entityState is state with the repositories entities are kept in.
func (w *fileWorld) entityState() state {
	w.t.Helper()
	s := w.state()
	for _, key := range append([]string{"pkgs-local"}, entityRepos...) {
		s.trees[key] = w.tree(key)
	}
	return s
}

// stillEntities fails when anything is stored that was not before.
func (w *fileWorld) stillEntities(step string, before state) {
	w.t.Helper()
	if after := w.entityState(); !reflect.DeepEqual(after, before) {
		w.t.Errorf("%s left\n%+v, want\n%+v", step, after, before)
	}
}

// text is member of a response's object as text.
func text(record map[string]any, member string) string {
	v, _ := record[member].(string)
	return v
}

// TestAccEntityEvidenceLifecycle: for an entity without a scope and for one
// in each of the three, a prepare gives the statement and the entity's
// route; the statement, signed and posted there, is stored as verified
// evidence, and with it the placeholder that holds the entity's id; every
// read finds it; and a revocation by the entity hides it until the same
// document is posted again. Evidence posted to the placeholder's own path
// is about the entity too (#2774, EVD-06; P23 ruling R2).
func TestAccEntityEvidenceLifecycle(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := entityWorld(t, st)
		for _, c := range []struct {
			name, query, prepare, repository string
			project, application             string
		}{
			{name: "without a scope", repository: "sbom-entity"},
			{name: "in a repository", query: "?repo=libs-local", prepare: `,"entity_repo":"libs-local"`, repository: "libs-local"},
			{name: "of a project", query: "?project=p1", prepare: `,"project_key":"p1"`, repository: "p1-sbom-entity", project: "p1"},
			{name: "of an application", query: "?application=shop", prepare: `,"application_key":"shop"`, repository: "shop-sbom-entity", application: "shop"},
		} {
			at := address{"sbom/" + sbomID, c.query}
			before := w.entityState()
			if got := w.lists("admin", at.url()); len(got) != 0 {
				t.Errorf("%s: read before a create: %v", c.name, got)
			}
			prepared := w.prepares("admin", "", prepareBody(`{"subject_type":"entity","entity_type":"sbom","entity_id":"`+sbomID+`"}`, c.prepare))
			if prepared.PostURL != at.url() || !strings.Contains(string(prepared.Payload), `"subject":[{"digest":`+sbomDigest+`}]`) {
				t.Errorf("%s: prepared %s for %s, want %s", c.name, prepared.Payload, prepared.PostURL, at.url())
			}
			w.stillEntities(c.name+": the read and the prepare", before)

			body := envelopeOf(prepared.Payload, "", w.sign(prepared.Payload, "signer"))
			created := w.posted("admin", prepared.PostURL, body)
			id, name := text(created, "id"), text(created, "name")
			if created["verified"] != true || created["repository"] != c.repository || created["path"] != sbomPath {
				t.Errorf("%s: created %v", c.name, created)
			}
			want := evidenceapi.Subject{
				Type: evidenceapi.SubjectEntity, Repository: c.repository, Path: sbomPath, SHA256: sha256Hex(sbomID),
				EntityType: "sbom", EntityID: sbomID, Project: c.project, Application: c.application,
			}
			if got := w.record(id).Subject; got != want {
				t.Errorf("%s: the record is about\n%+v, want\n%+v", c.name, got, want)
			}
			it, err := st.Items().Get(t.Context(), c.repository, false, sbomPath)
			if err != nil || it.Actual.SHA256 != sha256Hex(sbomID) || it.CreatedBy != "admin" {
				t.Errorf("%s: the placeholder is %+v, %v", c.name, it, err)
			}

			file := c.repository + "/" + sbomPath
			for _, target := range []string{
				at.url(), subjectBase + file, searchPath + "?repository_key=" + c.repository, at.url() + separator(c.query) + "predicate_categories=Workflow",
			} {
				if got := w.lists("admin", target); !slices.Equal(got, []string{id}) {
					t.Errorf("%s: GET %s lists %v, want %s", c.name, target, got, id)
				}
			}
			byID := decoded(t, w.must(w.byID("admin", id, ""), http.StatusOK))
			if !reflect.DeepEqual(byID["subject"], any(map[string]any{"name": "", "version": ""})) {
				t.Errorf("%s: a read by id names the subject %v, want it empty", c.name, byID["subject"])
			}

			w.must(w.send(http.MethodDelete, at.evidence(name), "admin", ""), http.StatusNoContent)
			if got := w.lists("admin", at.url()); len(got) != 0 {
				t.Errorf("%s: after the revocation: %v", c.name, got)
			}
			if got := w.lists("admin", at.url()+separator(c.query)+"include_revoked=true"); !slices.Equal(got, []string{id}) {
				t.Errorf("%s: after the revocation, with revoked evidence: %v", c.name, got)
			}
			if again := w.posted("admin", at.url(), body); text(again, "id") != id {
				t.Errorf("%s: the document posted again is %v, want it active under its id", c.name, again)
			}
			if got := w.lists("admin", at.url()); !slices.Equal(got, []string{id}) {
				t.Errorf("%s: after the reactivation: %v", c.name, got)
			}
		}

		// By the placeholder's path, which gives the entity no scope.
		at, file := address{"sbom/" + sbomID, "?project=p1"}, "p1-sbom-entity/"+sbomPath
		prepared := w.prepares("admin", "", prepareBody(`{"subject_type":"artifact","repo_path":"`+file+`"}`, ""))
		if prepared.PostURL != subjectBase+file || !strings.Contains(string(prepared.Payload), `"subject":[{"digest":`+sbomDigest+`}]`) {
			t.Errorf("by the placeholder's path: prepared %s for %s", prepared.Payload, prepared.PostURL)
		}
		created := w.posted("admin", prepared.PostURL, w.entityEnvelope(sbomDigest, "by its path"))
		subject := w.record(text(created, "id")).Subject
		if subject.Type != evidenceapi.SubjectEntity || subject.EntityType != "sbom" || subject.EntityID != sbomID || subject.Project != "" {
			t.Errorf("by the placeholder's path: the record is about %+v", subject)
		}
		if got := w.lists("admin", at.url()); len(got) != 2 || !slices.Contains(got, text(created, "id")) {
			t.Errorf("by the placeholder's path: the entity's evidence is %v, want it beside the first", got)
		}
		w.must(w.send(http.MethodDelete, at.evidence(text(created, "name")), "admin", ""), http.StatusNoContent)
		if got := w.lists("admin", subjectBase+file); len(got) != 1 {
			t.Errorf("by the placeholder's path: after a revocation by the entity: %v", got)
		}
	})
}

// separator is what a further query value follows query with.
func separator(query string) string {
	if query == "" {
		return "?"
	}
	return "&"
}

// TestAccEntityRefusesAndCreatesNothing: a statement that does not name
// exactly the entity, an address that is none and a repository that does
// not exist or cannot hold a placeholder are refused with nothing stored,
// the placeholder included; a second document about an entity is stored
// beside the first; and a placeholder a client overwrote refuses with 409
// until it is deleted, after which the next create stores it again.
func TestAccEntityRefusesAndCreatesNothing(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := entityWorld(t, st)
		const (
			statementText = `the statement's subject digest is not exactly {"<type>": "<id>"} of the entity`
			typeText      = "the entity type is not one path segment of 1 to 64 of the characters [-_.A-Za-z0-9], or is reserved"
			idText        = "the entity id is not one path segment of the characters [-_.A-Za-z0-9]"
			scopeText     = "an entity takes only one scope: a repository, a project or an application"
		)
		wrong := map[string]string{
			"another id":                  `{"sbom":"app-2"}`,
			"another type":                `{"scan":"app-1"}`,
			"the placeholder's digest":    `{"sha256":"` + sha256Hex(sbomID) + `"}`,
			"the entity and another name": `{"sbom":"app-1","scan":"app-1"}`,
		}
		at := address{path: "sbom/" + sbomID}
		file := subjectBase + "sbom-entity/" + sbomPath
		before := w.entityState()
		for name, digest := range wrong {
			refused(t, name, w.send(http.MethodPost, at.url(), "admin", w.entityEnvelope(digest, "a")), 400, statementText)
		}
		for name, c := range map[string]struct{ target, text string }{
			"a forbidden character in the id":   {"sbom/a%3Ab", idText},
			"an id of two segments":             {"sbom/a/b", idText},
			"a space in the type":               {"s%20bom/app-1", typeText},
			"a type past its length":            {strings.Repeat("a", 65) + "/app-1", typeText},
			"a type that is a file's digest":    {"sha256/app-1", typeText},
			"a repository and a project":        {"sbom/app-1?repo=libs-local&project=p1", scopeText},
			"a project and an application":      {"sbom/app-1?project=p1&application=shop", scopeText},
			"a remote repository":               {"sbom/app-1?repo=up", "repository up is remote, and entities are kept in a local or federated one"},
			"a virtual repository":              {"sbom/app-1?repo=virt", "repository virt is virtual, and entities are kept in a local or federated one"},
			"an artifact without a repository":  {"artifact/" + appPath, "the subject of type artifact needs a repository"},
			"a package without a version":       {"package-version/p23pkg?repo=libs-local", "the id of a package-version is <name>/versions/<version>"},
			"a build version in the wrong form": {"build-version/app", "the id of a build-version is <name>/<number> or <name>/<number>/<timestamp>"},
		} {
			refused(t, "create: "+name, w.send(http.MethodPost, entityBase+c.target, "admin", w.entityEnvelope(sbomDigest, "a")), 400, c.text)
			refused(t, "read: "+name, w.send(http.MethodGet, entityBase+c.target, "admin", ""), 400, c.text)
		}
		missing := address{"sbom/" + sbomID, "?project=p2"}
		const noRepository = "Repository p2-sbom-entity not found"
		refused(t, "a create in a missing repository", w.send(http.MethodPost, missing.url(), "admin", w.entityEnvelope(sbomDigest, "a")), 404, noRepository)
		refused(t, "a read in a missing repository", w.send(http.MethodGet, missing.url(), "admin", ""), 404, noRepository)
		refused(t, "a revocation in a missing repository", w.send(http.MethodDelete, missing.evidence("a.json"), "admin", ""), 404, noRepository)
		refused(t, "a prepare in a missing repository", w.prepare("admin", "",
			prepareBody(`{"subject_type":"entity","entity_type":"sbom","entity_id":"app-1"}`, `,"project_key":"p2"`)), 404, noRepository)
		refused(t, "a placeholder that is not stored, by its path", w.send(http.MethodPost, file, "admin", w.entityEnvelope(sbomDigest, "a")), 404,
			"File not found: sbom-entity/"+sbomPath)
		w.stillEntities("the refusals", before)

		first := w.posted("admin", at.url(), w.entityEnvelope(sbomDigest, "first"))
		second := w.posted("admin", at.url(), w.entityEnvelope(sbomDigest, "second"))
		stored := w.lists("admin", at.url())
		if len(stored) != 2 || !slices.Contains(stored, text(first, "id")) || !slices.Contains(stored, text(second, "id")) {
			t.Errorf("two documents about one entity: %v", stored)
		}
		before = w.entityState()
		refused(t, "the first document again", w.send(http.MethodPost, at.url(), "admin", w.entityEnvelope(sbomDigest, "first")), 409,
			"The subject already holds this evidence document")
		for name, digest := range wrong {
			refused(t, "by the placeholder's path: "+name, w.send(http.MethodPost, file, "admin", w.entityEnvelope(digest, "a")), 400, statementText)
		}
		w.stillEntities("the refusals about a stored entity", before)

		// Overwritten by a client with the rights: the folder is an
		// ordinary one.
		w.put("sbom-entity/"+sbomPath, "something else")
		changed := "sbom-entity/" + sbomPath + " does not hold the entity's id; delete it, and the next create stores it again"
		before = w.entityState()
		third := w.entityEnvelope(sbomDigest, "third")
		refused(t, "a create about an overwritten placeholder", w.send(http.MethodPost, at.url(), "admin", third), 409, changed)
		refused(t, "the same by its path", w.send(http.MethodPost, file, "admin", third), 409, changed)
		refused(t, "a prepare about an overwritten placeholder", w.prepare("admin", "",
			prepareBody(`{"subject_type":"entity","entity_type":"sbom","entity_id":"app-1"}`, "")), 409, changed)
		if got := w.lists("admin", at.url()); len(got) != 0 {
			t.Errorf("an overwritten placeholder's evidence is read: %v", got)
		}
		w.stillEntities("the refusals about an overwritten placeholder", before)
		w.must(w.send(http.MethodDelete, "/artifactory/sbom-entity/"+sbomPath, "admin", ""), http.StatusNoContent)
		created := w.posted("admin", at.url(), third)
		if got := w.lists("admin", at.url()); !slices.Contains(got, text(created, "id")) {
			t.Errorf("after the placeholder was deleted: %v, want %s", got, text(created, "id"))
		}
		it, err := st.Items().Get(t.Context(), "sbom-entity", false, sbomPath)
		if err != nil || it.Actual.SHA256 != sha256Hex(sbomID) {
			t.Errorf("the placeholder stored again: %+v, %v", it, err)
		}
	})
}

// TestAccEntityFirstCreatesRace: creates that all find no placeholder are
// each stored, and store one placeholder between them. On PostgreSQL the
// losers' transactions fail at the file the winner committed, and must be
// run again.
func TestAccEntityFirstCreatesRace(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := entityWorld(t, st)
		const racers = 3
		at := address{path: "sbom/" + sbomID}
		codes, answers := make([]int, racers), make([]string, racers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range racers {
			req := httptest.NewRequest(http.MethodPost, at.url(), strings.NewReader(w.entityEnvelope(sbomDigest, strconv.Itoa(i))))
			req.Header.Set("Authorization", support.Basic("admin", "pw")["Authorization"])
			wg.Go(func() {
				rec := httptest.NewRecorder()
				<-start
				w.h.ServeHTTP(rec, req)
				codes[i], answers[i] = rec.Code, rec.Body.String()
			})
		}
		close(start)
		wg.Wait()
		for i, code := range codes {
			if code != http.StatusCreated {
				t.Errorf("create %d of %d at once: %d %s", i, racers, code, answers[i])
			}
		}
		if got := w.lists("admin", at.url()); len(got) != racers {
			t.Errorf("%d creates at once stored %v", racers, got)
		}
	})
}

// TestAccEntityReservedTypesShareEvidence: an artifact, a package version
// and a build version are the stored file their id names. Evidence created
// by the entity is read and revoked by the file, and evidence created by
// the file by each spelling of the entity; and a prepare about the entity
// names the file's route.
func TestAccEntityReservedTypesShareEvidence(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := entityWorld(t, st)
		w.packages()
		w.put("pkgs-local/"+packagePath, packageContent)
		w.repository("pypi-local", repo.PyPI)
		sdist := support.TarGz(t, map[string]string{
			"p23pkg-1.0.0/PKG-INFO": "Metadata-Version: 2.1\nName: p23pkg\nVersion: 1.0.0\n",
		})
		const sdistPath = "p23pkg/1.0.0/p23pkg-1.0.0.tar.gz"
		w.put("pypi-local/"+sdistPath, sdist)
		w.publishRun("a/b", "7")
		var document, documentDigest string
		for _, line := range w.tree(accessapi.BuildInfoRepository) {
			if p, sum, file := strings.Cut(line, " "); file {
				document, documentDigest = p, sum
			}
		}
		if !strings.HasPrefix(document, "a%2Fb/7-") {
			t.Fatalf("the build's document is at %q", document)
		}

		pkg := evidenceapi.Subject{Type: evidenceapi.SubjectPackage, Name: "p23pkg", Version: "1.0.0"}
		artifact := evidenceapi.Subject{Type: evidenceapi.SubjectArtifact}
		build := evidenceapi.Subject{Type: evidenceapi.SubjectBuild}
		for _, c := range []struct {
			name string
			// spellings are addresses of the one file, file its repository and
			// path as a URL holds them.
			spellings    []address
			file, digest string
			// byEntity and byFile are the type, name and version stored for
			// evidence created by the entity's route and by the file's.
			byEntity, byFile evidenceapi.Subject
			path             string
		}{
			{
				"artifact",
				[]address{
					{"artifact/" + appPath, "?repo=libs-local"},
					{"artifact/" + strings.ReplaceAll(appPath, "/", "%2F"), "?repo=libs-local"},
					{"artifact/" + appPath, "?repo=virt"},
				},
				"libs-local/" + appPath, sha256Hex(appContent), artifact, artifact, appPath,
			},
			{
				"package-version of a type the package index links",
				[]address{{"package-version/p23pkg/versions/1.0.0", "?repo=pypi-local"}, {"artifact/" + sdistPath, "?repo=pypi-local"}},
				"pypi-local/" + sdistPath, sha256Hex(sdist), pkg, pkg, sdistPath,
			},
			{
				// A generic repository's packages are found by their folders and
				// not kept in the index, so only a request that names the version
				// says that the file leads it.
				"package-version of a type without file links",
				[]address{{"package-version/p23pkg/versions/1.0.0", "?repo=pkgs-local"}, {"package-version/p23pkg%2Fversions%2F1.0.0", "?repo=pkgs-local"}},
				"pkgs-local/" + packagePath, sha256Hex(packageContent), pkg, artifact, packagePath,
			},
			{
				"build-version",
				[]address{
					{"build-version/a/b/7", ""},
					{"build-version/a%2Fb%2F7", ""},
					{"build-version/a/b/7/" + strconv.FormatInt(buildStarted.Unix(), 10), ""},
					{"build-version/a/b/7/" + strconv.FormatInt(buildStarted.UnixMilli(), 10), ""},
				},
				accessapi.BuildInfoRepository + "/" + strings.ReplaceAll(document, "%", "%25"), documentDigest, build, build, document,
			},
		} {
			digest := `{"sha256":"` + c.digest + `"}`
			about := func(step, id string, want evidenceapi.Subject) {
				t.Helper()
				want.Repository, _, _ = strings.Cut(c.file, "/")
				want.Path, want.SHA256 = c.path, c.digest
				if got := w.record(id).Subject; got != want {
					t.Errorf("%s: %s: the record is about\n%+v, want\n%+v", c.name, step, got, want)
				}
			}
			everywhere := func(step string, want ...string) {
				t.Helper()
				slices.Sort(want)
				targets := []string{subjectBase + c.file}
				for _, at := range c.spellings {
					targets = append(targets, at.url())
				}
				for _, target := range targets {
					got := w.lists("admin", target)
					slices.Sort(got)
					if !slices.Equal(got, want) {
						t.Errorf("%s: %s: GET %s lists %v, want %v", c.name, step, target, got, want)
					}
				}
			}
			for i, at := range c.spellings {
				note := c.name + strconv.Itoa(i)
				entityType, id, _ := strings.Cut(at.path, "/")
				extra := ""
				if repository, scoped := strings.CutPrefix(at.query, "?repo="); scoped {
					extra = `,"entity_repo":"` + repository + `"`
				}
				prepared := w.prepares("admin", "", prepareBody(
					`{"subject_type":"entity","entity_type":"`+entityType+`","entity_id":"`+strings.ReplaceAll(id, "%2F", "/")+`"}`, extra))
				if prepared.PostURL != subjectBase+c.file || !strings.Contains(string(prepared.Payload), `"subject":[{"digest":`+digest+`}]`) {
					t.Errorf("%s: prepared %s for %s, want %s", c.name, prepared.Payload, prepared.PostURL, subjectBase+c.file)
				}

				byEntity := w.posted("admin", at.url(), w.entityEnvelope(digest, note+" by the entity"))
				about("created by "+at.url(), text(byEntity, "id"), c.byEntity)
				everywhere("created by the entity", text(byEntity, "id"))
				byFile := w.posted("admin", subjectBase+c.file, w.entityEnvelope(digest, note+" by the file"))
				about("created by the file", text(byFile, "id"), c.byFile)
				everywhere("created by the file", text(byEntity, "id"), text(byFile, "id"))

				w.must(w.send(http.MethodDelete, revokeBase+c.file+"/"+text(byEntity, "name"), "admin", ""), http.StatusNoContent)
				everywhere("the entity's revoked by the file", text(byFile, "id"))
				w.must(w.send(http.MethodDelete, at.evidence(text(byFile, "name")), "admin", ""), http.StatusNoContent)
				everywhere("the file's revoked by the entity")
			}
		}
	})
}

// publishRun publishes run number of the build name, started at
// buildStarted.
func (w *fileWorld) publishRun(name, number string) {
	w.t.Helper()
	w.must(support.Do(w.t, w.h, http.MethodPut, buildsPath, map[string]string{
		"Authorization": support.Basic("admin", "pw")["Authorization"],
		"Content-Type":  "application/vnd.org.jfrog.artifactory+json",
	}, `{"name":"`+name+`","number":"`+number+`","started":"2026-01-02T03:04:05.000+0000"}`), http.StatusNoContent)
}

// TestAccEntityRefusesLaterPhases: a release bundle version and an
// application version are refused 400 by name by every operation, whoever
// asks and whatever the scope, with nothing stored (P23 ruling R5).
func TestAccEntityRefusesLaterPhases(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := entityWorld(t, st)
		before := w.entityState()
		for entityType, refusal := range map[string]string{
			"release-bundle-version": "Release bundle subjects are not supported yet (planned for P24)",
			"application-version":    "Application version subjects are not supported yet (planned for P25)",
		} {
			for _, query := range []string{"", "?repo=libs-local", "?project=p1", "?application=shop"} {
				at := address{entityType + "/rb/1.0", query}
				for _, user := range []string{"admin", "carol"} {
					step := user + " " + at.url()
					refused(t, "create: "+step, w.send(http.MethodPost, at.url(), user, w.entityEnvelope(`{"`+entityType+`":"rb/1.0"}`, "a")), 400, refusal)
					refused(t, "read: "+step, w.send(http.MethodGet, at.url(), user, ""), 400, refusal)
					refused(t, "revoke: "+step, w.send(http.MethodDelete, at.evidence("a.json"), user, ""), 400, refusal)
				}
			}
			refused(t, "prepare: "+entityType, w.prepare("carol", "",
				prepareBody(`{"subject_type":"entity","entity_type":"`+entityType+`","entity_id":"rb/1.0"}`, "")), 400, refusal)
		}
		w.stillEntities("the refusals", before)
	})
}

// TestAccEntityRights: a create needs Read and Annotate, a read and a
// prepare Read, and a revocation Delete, on the placeholder's path or on
// the file a reserved type's id names, in a build's own section for a
// build. A package or build the caller may not read is answered as one
// that does not exist. A refusal stores nothing, the placeholder included.
func TestAccEntityRights(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := entityWorld(t, st)
		w.packages()
		w.put("pkgs-local/"+packagePath, packageContent)
		_, buildDigest := w.publish()
		const folder = ".entities/sbom/**"
		w.user("rhea", accessapi.ResourceArtifact, "sbom-entity", folder, accessapi.ActionRead)
		w.user("wes", accessapi.ResourceArtifact, "sbom-entity", folder, accessapi.ActionRead|accessapi.ActionAnnotate)
		w.user("dot", accessapi.ResourceArtifact, "sbom-entity", folder, accessapi.ActionRead|accessapi.ActionDelete)
		w.user("tess", accessapi.ResourceArtifact, "sbom-entity", ".entities/scan/**", accessapi.ActionRead|accessapi.ActionAnnotate|accessapi.ActionDelete)

		sbom := address{path: "sbom/" + sbomID}
		prepareSBOM := prepareBody(`{"subject_type":"entity","entity_type":"sbom","entity_id":"`+sbomID+`"}`, "")
		before := w.entityState()
		for _, stored := range []bool{false, true} {
			if stored {
				w.posted("wes", sbom.url(), w.entityEnvelope(sbomDigest, "by wes"))
				before = w.entityState()
			}
			for _, user := range []string{"rhea", "dot", "tess", "carol", "alice", ""} {
				status := http.StatusForbidden
				if user == "" {
					status = http.StatusUnauthorized
				}
				refused(t, user+" creates", w.send(http.MethodPost, sbom.url(), user, w.entityEnvelope(sbomDigest, "refused")), status, "")
			}
			for _, user := range []string{"rhea", "wes", "tess", "carol", ""} {
				status := http.StatusForbidden
				if user == "" {
					status = http.StatusUnauthorized
				}
				refused(t, user+" revokes", w.send(http.MethodDelete, sbom.evidence("a.json"), user, ""), status, "")
			}
			for _, user := range []string{"tess", "carol", "alice"} {
				refused(t, user+" reads", w.send(http.MethodGet, sbom.url(), user, ""), 403, "Forbidden")
				refused(t, user+" prepares", w.prepare(user, "", prepareSBOM), 404, "Repository sbom-entity not found")
			}
			refused(t, "a read without credentials", w.send(http.MethodGet, sbom.url(), "", ""), 401, "")
			for _, user := range []string{"rhea", "wes", "dot"} {
				if got := w.lists(user, sbom.url()); len(got) != btoi(stored) {
					t.Errorf("%s reads %v", user, got)
				}
				w.must(w.prepare(user, "", prepareSBOM), http.StatusOK)
			}
			w.stillEntities("the refusals and the reads", before)
		}
		name := w.records()[0].Name
		w.must(w.send(http.MethodDelete, sbom.evidence(name), "dot", ""), http.StatusNoContent)
		if got := w.lists("rhea", sbom.url()); len(got) != 0 {
			t.Errorf("after dot's revocation rhea reads %v", got)
		}

		// The file of a reserved type decides: bob reads the artifact, pam
		// the package and dave the build, and each other holds nothing there.
		for _, c := range []struct {
			name, reader, stranger string
			at                     address
			digest                 string
			// writer says that the reader may attach too.
			writer bool
			// The stranger's answers to a create and a read: an artifact's
			// path is refused as its own route refuses it.
			create, read int
		}{
			{"an artifact", "bob", "carol", address{"artifact/" + appPath, "?repo=libs-local"}, sha256Hex(appContent), false, 403, 403},
			{"a package", "pam", "carol", address{"package-version/p23pkg/versions/1.0.0", "?repo=pkgs-local"}, sha256Hex(packageContent), true, 404, 200},
			// alice holds rights on artifacts and none on a build.
			{"a build", "dave", "alice", address{"build-version/app/1", ""}, buildDigest, true, 404, 200},
		} {
			body := w.entityEnvelope(`{"sha256":"`+c.digest+`"}`, c.name)
			before := w.entityState()
			refused(t, c.stranger+" creates about "+c.name, w.send(http.MethodPost, c.at.url(), c.stranger, body), c.create, "")
			refused(t, c.stranger+" revokes about "+c.name, w.send(http.MethodDelete, c.at.evidence("a.json"), c.stranger, ""), 403, "Forbidden")
			refused(t, c.reader+" revokes about "+c.name, w.send(http.MethodDelete, c.at.evidence("a.json"), c.reader, ""), 403, "Forbidden")
			if !c.writer {
				refused(t, c.reader+" creates about "+c.name, w.send(http.MethodPost, c.at.url(), c.reader, body), 403, "Forbidden")
			}
			w.stillEntities("the refusals about "+c.name, before)
			creator := "admin"
			if c.writer {
				creator = c.reader
			}
			id := text(w.posted(creator, c.at.url(), body), "id")
			if got := w.lists(c.reader, c.at.url()); !slices.Equal(got, []string{id}) {
				t.Errorf("%s reads %v about %s, want %s", c.reader, got, c.name, id)
			}
			if c.read != http.StatusOK {
				refused(t, c.stranger+" reads about "+c.name, w.send(http.MethodGet, c.at.url(), c.stranger, ""), c.read, "")
			} else if got := w.lists(c.stranger, c.at.url()); len(got) != 0 {
				t.Errorf("%s reads %v about %s", c.stranger, got, c.name)
			}
		}
	})
}

// TestAccEntityQuery: the evidence queries over GraphQL, and the Reader
// they ask, answer by an entity type and its scope, with an id and
// without, what the entity's own route answers: a reserved type's id is
// its file, and a reserved type alone is every subject of its kind there.
func TestAccEntityQuery(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := entityWorld(t, st)
		w.packages()
		w.put("pkgs-local/"+packagePath, packageContent)
		w.put("pkgs-local/loose.txt", "loose")
		w.publishRun("a/b", "7")
		w.publishRun("other", "1")
		digests := map[string]string{}
		for _, line := range w.tree(accessapi.BuildInfoRepository) {
			if p, sum, file := strings.Cut(line, " "); file {
				name, _, _ := strings.Cut(p, "/")
				digests[name] = sum
			}
		}
		create := func(path, query, digest string) string {
			t.Helper()
			return text(w.posted("admin", entityBase+path+query, w.entityEnvelope(digest, path+query)), "id")
		}
		ofFile := func(digest string) string { return `{"sha256":"` + digest + `"}` }
		app := create("artifact/"+appPath, "?repo=libs-local", ofFile(sha256Hex(appContent)))
		loose := create("artifact/loose.txt", "?repo=pkgs-local", ofFile(sha256Hex("loose")))
		pkg := create("package-version/p23pkg/versions/1.0.0", "?repo=pkgs-local", ofFile(sha256Hex(packageContent)))
		build := create("build-version/a/b/7", "", ofFile(digests["a%2Fb"]))
		other := create("build-version/other/1", "", ofFile(digests["other"]))
		unscoped := create("sbom/app-1", "", sbomDigest)
		second := create("sbom/app-2", "", `{"sbom":"app-2"}`)
		inRepository := create("sbom/app-1", "?repo=libs-local", sbomDigest)
		inProject := create("sbom/app-1", "?project=p1", sbomDigest)
		inApplication := create("sbom/app-1", "?application=shop", sbomDigest)

		r := w.readers()
		for _, c := range []struct {
			name  string
			query evidenceapi.Query
			want  []string
			// readBy is a user beside the administrator who is shown all of it.
			readBy string
		}{
			{"an artifact", evidenceapi.Query{EntityType: "artifact", EntityID: appPath, Repository: "libs-local"}, []string{app}, "bob"},
			{"an artifact through the virtual repository", evidenceapi.Query{EntityType: "artifact", EntityID: appPath, Repository: "virt"}, []string{app}, "bob"},
			{"an artifact that leads a package", evidenceapi.Query{EntityType: "artifact", EntityID: packagePath, Repository: "pkgs-local"}, []string{pkg}, "pam"},
			{"every artifact of a repository", evidenceapi.Query{EntityType: "artifact", Repository: "pkgs-local"}, []string{loose, pkg}, ""},
			{"an artifact that is not there", evidenceapi.Query{EntityType: "artifact", EntityID: "none.bin", Repository: "libs-local"}, nil, ""},
			{"a package version", evidenceapi.Query{EntityType: "package-version", EntityID: "p23pkg/versions/1.0.0", Repository: "pkgs-local"}, []string{pkg}, "pam"},
			{"every package version of a repository", evidenceapi.Query{EntityType: "package-version", Repository: "pkgs-local"}, []string{pkg}, "pam"},
			{"a package version that is not there", evidenceapi.Query{EntityType: "package-version", EntityID: "p23pkg/versions/2.0.0", Repository: "pkgs-local"}, nil, ""},
			{"a malformed package version", evidenceapi.Query{EntityType: "package-version", EntityID: "p23pkg", Repository: "pkgs-local"}, nil, ""},
			{"a build version", evidenceapi.Query{EntityType: "build-version", EntityID: "a/b/7"}, []string{build}, ""},
			{"a build version at its time", evidenceapi.Query{
				EntityType: "build-version", EntityID: "a/b/7/" + strconv.FormatInt(buildStarted.UnixMilli(), 10),
			}, []string{build}, ""},
			{"every build version", evidenceapi.Query{EntityType: "build-version"}, []string{build, other}, ""},
			{"a build version of another project", evidenceapi.Query{EntityType: "build-version", EntityID: "a/b/7", Project: "p1"}, nil, ""},
			{"every build version of another project", evidenceapi.Query{EntityType: "build-version", Project: "p1"}, nil, ""},
			{"an entity in a repository", evidenceapi.Query{EntityType: "sbom", EntityID: "app-1", Repository: "sbom-entity"}, []string{unscoped}, ""},
			{"every entity of a type in a repository", evidenceapi.Query{EntityType: "sbom", Repository: "sbom-entity"}, []string{unscoped, second}, ""},
			{"an entity of a project", evidenceapi.Query{EntityType: "sbom", EntityID: "app-1", Project: "p1"}, []string{inProject}, ""},
			{"every entity of a project", evidenceapi.Query{EntityType: "sbom", Project: "p1"}, []string{inProject}, ""},
			{"an entity of an application", evidenceapi.Query{EntityType: "sbom", EntityID: "app-1", Application: "shop"}, []string{inApplication}, ""},
			// Without a scope a query asks every repository, as no route does.
			{"an entity in any scope", evidenceapi.Query{EntityType: "sbom", EntityID: "app-1"}, []string{unscoped, inRepository, inProject, inApplication}, ""},
			{"an entity that is not there", evidenceapi.Query{EntityType: "sbom", EntityID: "app-3"}, nil, ""},
		} {
			want := slices.Sorted(slices.Values(c.want))
			users := map[string][]string{"admin": want, "carol": nil}
			if c.readBy != "" {
				users[c.readBy] = want
			}
			var where []string
			for _, member := range []struct{ name, value string }{
				{"entityType", c.query.EntityType},
				{"entityId", c.query.EntityID},
				{"repositoryKey", c.query.Repository},
				{"projectKey", c.query.Project},
				{"applicationKey", c.query.Application},
			} {
				if member.value != "" {
					where = append(where, member.name+`: "`+member.value+`"`)
				}
			}
			body := queryBody(`{ evidence { searchEvidence(where: { hasSubjectWith: { ` + strings.Join(where, ", ") +
				` } }) { totalCount edges { node { evidenceId } } } } }`)
			for user, want := range users {
				ctx := r.as(user)
				got := matchIDs(r.all(ctx, c.query, 1))
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("%s: the reader shows %s %v, want %v", c.name, user, got, want)
				}
				if n, err := r.Count(ctx, c.query); err != nil || n != len(want) {
					t.Errorf("%s: the reader counts %d for %s, %v; want %d", c.name, n, user, err, len(want))
				}
				found, _ := w.evidenceData(user, body)["searchEvidence"].(map[string]any)
				got = nodeIDs(t, found)
				slices.Sort(got)
				if !slices.Equal(got, want) || found["totalCount"] != float64(len(want)) {
					t.Errorf("%s: the query answers %s %v of %v, want %v", c.name, user, got, found["totalCount"], want)
				}
			}
		}
	})
}

// TestAccEntityRevokeIgnoresRequestBody: a revocation by an entity reads no
// body, at the {param} and at the wildcard pattern. Both are mounted
// outside the management body limit, so one that read its body would read
// it unbounded (internal/app TestAccEveryBodyRouteIsBounded lists them as
// reading none).
func TestAccEntityRevokeIgnoresRequestBody(t *testing.T) {
	overStores(t, func(t *testing.T, st harness.Store) {
		w := entityWorld(t, st)
		for _, c := range []struct{ target, pattern string }{
			{"sbom/app-1/e.json", "{type}/{id}/{evidenceName}"},
			{"artifact/" + appPath + "/e.json?repo=libs-local", "{type}/{id}/*"},
		} {
			path, _, _ := strings.Cut(c.target, "?")
			// A response is evidence only for the route that ran.
			router := w.h.(chi.Router) //nolint:forcetypeassert // the router is chi's
			if got, want := router.Find(chi.NewRouteContext(), http.MethodDelete, entityBase+path), entityBase+c.pattern; got != want {
				t.Errorf("DELETE %s: matched %q, want %q", c.target, got, want)
				continue
			}
			rec := support.DoWithBody(t, w.h, http.MethodDelete, entityBase+c.target, support.Basic("admin", "pw"), support.UnreadBody(t))
			if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
				t.Errorf("DELETE %s: %d %s, want 204 and no body", c.target, rec.Code, rec.Body)
			}
		}
	})
}
