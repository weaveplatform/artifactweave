package lifecycleproof

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

const proofToken = "lifecycle-proof-private-token"

// server is the part of the Access API the proof reads, holding what a test
// gives it. A stage is keyed by its project and its name.
type server struct {
	stages       map[string]map[string]any
	lifecycles   map[string][]string
	release      string
	environments []string
}

func (s *server) start(t *testing.T) string {
	t.Helper()
	answer := func(w http.ResponseWriter, body any) {
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("encode the answer: %v", err)
		}
	}
	named := func(names []string) []map[string]any {
		all := []map[string]any{}
		for _, name := range names {
			all = append(all, map[string]any{"name": name, "scope": "global"})
		}
		return all
	}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+proofToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	r.Get("/access/api/v2/stages/{name}", func(w http.ResponseWriter, r *http.Request) {
		stage, ok := s.stages[r.URL.Query().Get("project_key")+"/"+chi.URLParam(r, "name")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		answer(w, stage)
	})
	r.Get("/access/api/v2/lifecycle", func(w http.ResponseWriter, r *http.Request) {
		answer(w, map[string]any{"release_stage": s.release, "categories": []map[string]any{
			{"category": "promote", "stages": named(s.lifecycles[r.URL.Query().Get("project_key")])},
			{"category": "release", "stages": named([]string{s.release})},
		}})
	})
	r.Get("/access/api/v1/projects/{key}/environments", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, named(s.environments))
	})
	ts := httptest.NewServer(r)
	t.Cleanup(ts.Close)
	return ts.URL
}

// revision returns the reference's fixture output for one revision and a
// server that holds exactly that.
func revision(n int) (map[string]any, *server) {
	spare := "promote"
	if n == 1 {
		spare = "none"
	}
	promote := map[int][]string{
		1: {"DEV", "TFQA", "tflc-UAT"}, 2: {"DEV", "tflc-UAT", "TFSPARE"}, 3: {"DEV"},
	}[n]
	used := []string{}
	if slices.Contains(promote, "tflc-UAT") {
		used = []string{"tflc"}
	}
	stage := func(name, category string) map[string]any {
		return map[string]any{
			"name": name, "category": category, "scope": "global", "used_in_lifecycles": []string{},
			"created": 1000, "modified": 1000 + n,
		}
	}
	uat := stage("tflc-UAT", "promote")
	uat["scope"], uat["project_key"], uat["used_in_lifecycles"] = "project", "tflc", used
	return map[string]any{
		"revision": n, "project_key": "tflc", "promote_stages": promote,
		"stages": map[string]any{
			"global":  map[string]any{"name": "TFQA", "category": "promote", "project_key": nil},
			"project": map[string]any{"name": "tflc-UAT", "category": "promote", "project_key": "tflc"},
			"spare":   map[string]any{"name": "TFSPARE", "category": spare, "project_key": nil},
		},
	}, &server{
		stages: map[string]map[string]any{
			"/TFQA": stage("TFQA", "promote"), "tflc/tflc-UAT": uat, "/TFSPARE": stage("TFSPARE", spare),
		},
		lifecycles:   map[string][]string{"": {"DEV"}, "tflc": promote},
		release:      "PROD",
		environments: []string{"DEV", "PROD", "tflc-UAT"},
	}
}

// write stores v as JSON in a new file and returns its path.
func write(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "file.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUnitCheckComparesStagesAndLifecycles(t *testing.T) {
	check := func(t *testing.T, step string, n int, change func(*server)) error {
		t.Helper()
		f, s := revision(n)
		change(s)
		state := write(t, stageTimes{Created: 1000, Modified: 1001})
		return Run(t.Context(), step, write(t, f), state, s.start(t)+"/", proofToken)
	}
	gone := func(s *server) { s.stages, s.lifecycles = nil, map[string][]string{"": {"DEV"}} }

	for name, tc := range map[string]struct {
		step   string
		n      int
		change func(*server)
	}{
		"revision 1": {"revision-1", 1, func(*server) {}},
		"revision 2": {"revision-2", 2, func(*server) {}},
		"revision 3": {"revision-3", 3, func(*server) {}},
		"destroyed":  {"destroyed", 3, gone},
	} {
		t.Run(name, func(t *testing.T) {
			if err := check(t, tc.step, tc.n, tc.change); err != nil {
				t.Fatal(err)
			}
		})
	}

	for name, tc := range map[string]struct {
		step   string
		n      int
		change func(*server)
		want   string
	}{
		"wrong order": {
			"revision-1", 1, func(s *server) { s.lifecycles["tflc"] = []string{"DEV", "tflc-UAT", "TFQA"} },
			`lists ["promote:DEV" "promote:tflc-UAT" "promote:TFQA" "release:PROD"]`,
		},
		"stage missing from the lifecycle": {
			"revision-1", 1, func(s *server) { s.lifecycles["tflc"] = []string{"DEV", "TFQA"} },
			`lists ["promote:DEV" "promote:TFQA" "release:PROD"]`,
		},
		"another release stage": {
			"revision-3", 3, func(s *server) { s.release = "LIVE" }, `the release stage "LIVE"`,
		},
		"wrong category": {
			"revision-2", 2, func(s *server) { s.stages["/TFSPARE"]["category"] = "none" },
			`stage TFSPARE reads name "TFSPARE", category "none"`,
		},
		"wrong scope": {
			"revision-1", 1, func(s *server) { s.stages["tflc/tflc-UAT"]["scope"] = "global" }, `scope "global", project "tflc"; want`,
		},
		"wrong project": {
			"revision-1", 1, func(s *server) { s.stages["tflc/tflc-UAT"]["project_key"] = "other" }, `project "other"; want`,
		},
		"missing stage": {
			"revision-1", 1, func(s *server) { delete(s.stages, "/TFQA") }, "GET /access/api/v2/stages/TFQA answered 404, want 200",
		},
		"stage not used in the lifecycle": {
			"revision-1", 1, func(s *server) { s.stages["tflc/tflc-UAT"]["used_in_lifecycles"] = []string{} },
			`stage tflc-UAT is used in the lifecycles [], want ["tflc"]`,
		},
		"environment not listed": {
			"revision-1", 1, func(s *server) { s.environments = []string{"DEV", "PROD"} },
			"GET /access/api/v1/projects/tflc/environments does not list tflc-UAT",
		},
		"stage left after destroy": {
			"destroyed", 3, func(s *server) { delete(s.stages, "/TFQA") },
			"GET /access/api/v2/stages/tflc-UAT?project_key=tflc answered 200, want 404",
		},
		"global lifecycle changed": {
			"destroyed", 3, func(s *server) { gone(s); s.lifecycles[""] = []string{"DEV", "TFQA"} },
			`GET /access/api/v2/lifecycle lists ["promote:DEV" "promote:TFQA" "release:PROD"]`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := check(t, tc.step, tc.n, tc.change)
			if !errors.Is(err, errMismatch) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want a mismatch holding %q", err, tc.want)
			}
		})
	}
}

func TestUnitRevisionTwoRequiresAnInPlaceChange(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	first, before := revision(1)
	if err := Run(t.Context(), "revision-1", write(t, first), state, before.start(t), proofToken); err != nil {
		t.Fatal(err)
	}
	second := func(t *testing.T, statePath string, change func(spare map[string]any)) error {
		t.Helper()
		f, s := revision(2)
		change(s.stages["/TFSPARE"])
		return Run(t.Context(), "revision-2", write(t, f), statePath, s.start(t), proofToken)
	}
	same := func(map[string]any) {}

	if err := second(t, state, same); err != nil {
		t.Fatalf("a change in place: %v", err)
	}
	for name, tc := range map[string]struct {
		state  string
		change func(map[string]any)
		target error
		want   string
	}{
		"unchanged modified": {
			state, func(spare map[string]any) { spare["modified"] = 1001 }, errMismatch, "reads modified 1001, want later than 1001",
		},
		"changed created": {
			state, func(spare map[string]any) { spare["created"] = 1002 }, errMismatch, "was created at 1000 and now reads 1002",
		},
		"missing state file": {
			filepath.Join(t.TempDir(), "absent.json"), same, os.ErrNotExist, "read the state file that revision-1 writes",
		},
		"state file without times": {write(t, map[string]any{}), same, errState, "it has no times"},
		"unreadable state file":    {write(t, "times"), same, errState, "cannot unmarshal"},
	} {
		t.Run(name, func(t *testing.T) {
			err := second(t, tc.state, tc.change)
			if !errors.Is(err, tc.target) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %v holding %q", err, tc.target, tc.want)
			}
		})
	}
}

func TestUnitRunRefusesBadInputs(t *testing.T) {
	valid, s := revision(1)
	base := s.start(t)
	with := func(change func(map[string]any)) string {
		f, _ := revision(1)
		change(f)
		return write(t, f)
	}
	unwritable := filepath.Join(t.TempDir(), "absent", "state.json")
	for name, tc := range map[string]struct {
		step, fixture, state, base, token, want string
	}{
		"unknown step":        {"revision-4", write(t, valid), "", base, proofToken, errStep.Error()},
		"missing fixture":     {"revision-1", unwritable, "", base, proofToken, "read the fixture"},
		"fixture is not JSON": {"revision-1", write(t, "fixture"), "", base, proofToken, "invalid fixture"},
		"another revision":    {"revision-2", write(t, valid), "", base, proofToken, "it is of revision 1"},
		"fixture without a project": {
			"revision-1", with(func(f map[string]any) { delete(f, "project_key") }), "", base, proofToken, "it needs project_key",
		},
		"fixture without a stage": {
			"revision-1", with(func(f map[string]any) { delete(f["stages"].(map[string]any), "spare") }), "", base, proofToken,
			"a stage has no name or no category",
		},
		"wrong token":      {"revision-1", write(t, valid), "", base, "other", "answered 401, want 200"},
		"unreachable":      {"destroyed", write(t, valid), "", "http://127.0.0.1:0", proofToken, "GET /access/api/v2/stages/TFQA"},
		"invalid URL":      {"destroyed", write(t, valid), "", "http://[", proofToken, "GET /access/api/v2/stages/TFQA"},
		"unwritable state": {"revision-1", write(t, valid), unwritable, base, proofToken, "write the state file"},
	} {
		t.Run(name, func(t *testing.T) {
			err := Run(t.Context(), tc.step, tc.fixture, tc.state, tc.base, tc.token)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to hold %q", err, tc.want)
			}
			if strings.Contains(err.Error(), proofToken) {
				t.Fatalf("the error holds the token: %v", err)
			}
		})
	}
	t.Run("answer is not JSON", func(t *testing.T) {
		r := chi.NewRouter()
		r.Get("/*", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("proxy page")) })
		ts := httptest.NewServer(r)
		defer ts.Close()
		err := Run(t.Context(), "revision-1", write(t, valid), "", ts.URL, proofToken)
		if err == nil || !strings.Contains(err.Error(), "decode the answer") {
			t.Fatalf("error = %v, want a decoding error", err)
		}
	})
}
