package acceptance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cucumber/godog"
	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/postgres"
)

// registerIntegratedWorkers adds the steps of the integrated workers
// sessions (QUA-04, #2326): a recorder every worker posts its payload to,
// workers saved from a table in four roles, the checks of what each role
// recorded, and the few reads and one write of the owner's store that no
// public API offers: whether the after-action consumer has caught up, the
// position of the event stream, the after-action queue, and the expiry
// sweep's schedule.
func (w *world) registerIntegratedWorkers(sc *godog.ScenarioContext) {
	sc.Step(`^a worker recorder is running$`, w.startRecorder)
	sc.Step(`^I run jf "([^"]*)" for the integrated remote download refusal$`, w.runIntegratedRemoteDownload)
	sc.Step(`^a recording worker is saved for each of these actions:$`, w.saveRecording)
	sc.Step(`^a decoy worker bound to "([^"]*)" is saved for each of them that a repository selects$`, w.saveDecoys)
	sc.Step(`^a stopping worker is saved for each of these actions:$`, w.saveStopping)
	sc.Step(`^a sentinel worker is saved for each of these actions:$`, w.saveSentinels)
	sc.Step(`^within (\d+) seconds the recording worker of "([^"]*)" has run$`, w.recordingRan)
	sc.Step(`^the recording BEFORE_TOKEN_EXPIRY worker is saved and the token expiry sweep falls due$`, w.expiryFallsDue)
	sc.Step(`^within (\d+) seconds every recording worker has run once with its action's documented payload$`, w.everyRecordingRanOnce)
	sc.Step(`^the recording workers cover every action the matrix gives a producer$`, w.recordingCoversMatrix)
	sc.Step(`^no decoy worker has run$`, w.noDecoyRan)
	sc.Step(`^each stopping worker has run, and refused, once$`, w.eachStoppingRanOnce)
	sc.Step(`^within (\d+) seconds the sentinel workers have run only for "([^"]*)"$`, w.sentinelsOnlyFor)
	sc.Step(`^the workers after-action consumer has caught up$`, w.afterActionsCaughtUp)
	sc.Step(`^I note the position of the event stream$`, w.noteEventStream)
	sc.Step(`^the event stream has not moved and no after-action is queued$`, w.eventStreamUnmoved)
	sc.Step(`^the replication peer's "([^"]*)" holds "([^"]*)" with content "([^"]*)"$`, w.peerHolds)
	sc.Step(`^the replication peer's "([^"]*)" holds "([^"]*)"$`, w.peerHasItem)
	sc.Step(`^the replication peer's "([^"]*)" lacks "([^"]*)"$`, w.peerLacks)
	sc.Step(`^the replication peer's "([^"]*)" has no property "([^"]*)" on "([^"]*)"$`, w.peerLacksProperty)
}

// integrated is a scenario's integrated session: its recorder, the
// catalogue it checks payloads against, and the workers it saved.
type integrated struct {
	recorder  *workerRecorder
	catalogue map[string]catalogueAction
	workers   []integratedWorker
	// expiry is the BEFORE_TOKEN_EXPIRY row of the recording table, saved
	// only when the sweep is made due (expiryFallsDue).
	expiry *integratedWorker
	// events is the event stream's position noted before the refused
	// operations.
	events int64
}

// integratedWorker is one saved worker: its role (recording, decoy,
// stopping or sentinel), its key and action, and, for a recording one,
// the payload member it must carry.
type integratedWorker struct {
	role, key, action string
	repos, include    []string
	check             string
}

// catalogueAction is what the session reads of a catalogue entry: whether
// a worker of the action decides (returns a status) and the members of its
// sample payload.
type catalogueAction struct {
	decides bool
	members []string
	repo    bool
}

// workerRecorder is the host every worker of the session posts its
// payload to, by its key, through axios. It listens where startOutbound's
// host does, on an address that is not loopback, because workers never
// reach loopback, and is allow-listed by its exact origin.
type workerRecorder struct {
	srv    *http.Server
	origin string
	mu     sync.Mutex
	runs   map[string][]map[string]any
	last   time.Time
}

func (r *workerRecorder) of(key string) []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.runs[key])
}

func (r *workerRecorder) count(key string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.runs[key])
}

// quiet waits until no worker has posted for a while, so a run the
// session caused twice has had time to post again before the counts are
// read. After-actions run from a durable queue; the gap only has to cover
// the queue's poll, not any bound of the product.
func (r *workerRecorder) quiet(ctx context.Context, gap, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		r.mu.Lock()
		since := time.Since(r.last)
		r.mu.Unlock()
		if since >= gap {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("workers kept running for %s", limit)
		}
		select {
		case <-time.After(gap - since):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// startRecorder starts the scenario's recorder; its origin is {recorder}.
func (w *world) startRecorder() error {
	ip, err := nonLoopbackIPv4()
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
	if err != nil {
		return fmt.Errorf("listen on %s: %w", ip, err)
	}
	rec := &workerRecorder{origin: "http://" + l.Addr().String(), runs: map[string][]map[string]any{}}
	r := chi.NewRouter()
	r.Post("/record/{key}", func(rw http.ResponseWriter, req *http.Request) {
		var data map[string]any
		if err := json.NewDecoder(io.LimitReader(req.Body, 1<<20)).Decode(&data); err != nil {
			http.Error(rw, err.Error(), http.StatusBadRequest)
			return
		}
		rec.mu.Lock()
		key := chi.URLParam(req, "key")
		rec.runs[key] = append(rec.runs[key], data)
		rec.last = time.Now()
		rec.mu.Unlock()
		rw.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(rw, `{}`)
	})
	rec.srv = &http.Server{Handler: r, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = rec.srv.Serve(l) }()
	w.session().recorder = rec
	if w.vars == nil {
		w.vars = map[string]string{}
	}
	w.vars["recorder"] = rec.origin
	w.closers = append(w.closers, func() { _ = rec.srv.Close() })
	return nil
}

func (w *world) session() *integrated {
	if w.integrated == nil {
		w.integrated = &integrated{}
	}
	return w.integrated
}

// aliases are the action names a worker may be saved under that the
// catalogue lists under another name, whose payload they share.
var aliases = map[string]string{
	"BEFORE_UPLOAD_REQUEST":      "BEFORE_UPLOAD",
	"BEFORE_REMOTE_INFO_REQUEST": "BEFORE_REMOTE_INFO",
	"AFTER_SAVE":                 "AFTER_CREATE",
}

// loadCatalogue reads the actions the server lists, once per scenario.
func (w *world) loadCatalogue() (map[string]catalogueAction, error) {
	s := w.session()
	if s.catalogue != nil {
		return s.catalogue, nil
	}
	body, err := replicationFixtureRequest(w, http.MethodGet, "/worker/api/v2/actions", "", http.StatusOK)
	if err != nil {
		return nil, err
	}
	var list []struct {
		Action struct {
			Name        string `json:"name"`
			Application string `json:"application"`
		} `json:"action"`
		Async         bool   `json:"async"`
		FilterType    string `json:"filterType"`
		SamplePayload string `json:"samplePayload"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("the catalogue: %w", err)
	}
	out := map[string]catalogueAction{}
	for _, a := range list {
		var sample map[string]any
		if err := json.Unmarshal([]byte(a.SamplePayload), &sample); err != nil {
			return nil, fmt.Errorf("the sample payload of %s: %w", a.Action.Name, err)
		}
		members := make([]string, 0, len(sample))
		for k := range sample {
			members = append(members, k)
		}
		slices.Sort(members)
		out[a.Action.Name] = catalogueAction{
			decides: !a.Async && a.Action.Application != "worker",
			members: members,
			repo:    a.FilterType == "FILTER_REPO",
		}
	}
	for alias, name := range aliases {
		out[alias] = out[name]
	}
	s.catalogue = out
	return out, nil
}

// saveRecording saves one PROCEED worker for each row, keyed qua-<action>,
// that posts its payload to the recorder. A SCHEDULED_EVENT row is given
// a daily cron for a minute between 30 and 90 seconds ahead, so it runs
// once in the session and not again for a day. The BEFORE_TOKEN_EXPIRY
// row is kept and saved by expiryFallsDue at the end of the session.
func (w *world) saveRecording(table *godog.Table) error {
	rows, err := workerRows(table, "recording", "qua-")
	if err != nil {
		return err
	}
	for i := range rows {
		if rows[i].action == "BEFORE_TOKEN_EXPIRY" {
			w.session().expiry = &rows[i]
			continue
		}
		if err := w.saveWorker(rows[i], "PROCEED"); err != nil {
			return err
		}
	}
	return nil
}

// saveDecoys saves, for each recording worker whose action a repository
// filter selects, the same worker bound to repo alone, which the session
// never touches. BEFORE_BUILD_INFO_SAVE accepts a filter and ignores it
// (decision 0026, Build-info gates), so it has no decoy.
func (w *world) saveDecoys(repo string) error {
	catalogue, err := w.loadCatalogue()
	if err != nil {
		return err
	}
	recording := slices.Clone(w.session().workers)
	if e := w.session().expiry; e != nil {
		recording = append(recording, *e)
	}
	for _, r := range recording {
		if r.role != "recording" || !catalogue[r.action].repo || r.action == "BEFORE_BUILD_INFO_SAVE" {
			continue
		}
		d := integratedWorker{role: "decoy", key: "decoy-" + slug(r.action), action: r.action, repos: []string{repo}}
		if err := w.saveWorker(d, "PROCEED"); err != nil {
			return err
		}
	}
	return nil
}

// saveStopping saves one worker for each row, keyed stop-<action>, that
// posts its payload and answers STOP with stopMessage.
func (w *world) saveStopping(table *godog.Table) error {
	rows, err := workerRows(table, "stopping", "stop-")
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err := w.saveWorker(r, "STOP"); err != nil {
			return err
		}
	}
	return nil
}

// saveSentinels saves one after-action worker for each row, keyed
// sentinel-<action>, that posts its payload.
func (w *world) saveSentinels(table *godog.Table) error {
	rows, err := workerRows(table, "sentinel", "sentinel-")
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err := w.saveWorker(r, "PROCEED"); err != nil {
			return err
		}
	}
	return nil
}

// workerRows reads a table whose header names action, and optionally
// repository (keys separated by commas), include (patterns separated by
// commas) and check.
func workerRows(table *godog.Table, role, prefix string) ([]integratedWorker, error) {
	if len(table.Rows) < 2 {
		return nil, errors.New("the table lists no action")
	}
	var head []string
	for _, c := range table.Rows[0].Cells {
		head = append(head, c.Value)
	}
	var out []integratedWorker
	for _, row := range table.Rows[1:] {
		r := integratedWorker{role: role}
		for i, c := range row.Cells {
			switch head[i] {
			case "action":
				r.action, r.key = c.Value, prefix+slug(c.Value)
			case "repository":
				r.repos = list(c.Value)
			case "include":
				r.include = list(c.Value)
			case "check":
				r.check = c.Value
			default:
				return nil, fmt.Errorf("unknown column %q", head[i])
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func list(s string) []string {
	var out []string
	for v := range strings.SplitSeq(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func slug(action string) string { return strings.ReplaceAll(strings.ToLower(action), "_", "-") }

// stopMessage is the message a stopping worker refuses with.
func stopMessage(action string) string { return action + " refused by the integrated session" }

// saveWorker saves r enabled through the Workers API, as jf worker deploy
// does, with source code that posts data to the recorder and then answers
// as its action's results are read: a status for an action that decides,
// a message for the others.
func (w *world) saveWorker(r integratedWorker, answer string) error {
	catalogue, err := w.loadCatalogue()
	if err != nil {
		return err
	}
	a, ok := catalogue[r.action]
	if !ok {
		return fmt.Errorf("the catalogue does not list %s", r.action)
	}
	rec := w.session().recorder
	if rec == nil {
		return errors.New("no worker recorder is running")
	}
	result := `{ message: 'recorded' }`
	if a.decides {
		message := ""
		if answer == "STOP" {
			message = stopMessage(r.action)
		}
		result = fmt.Sprintf(`{ status: %q, message: %q }`, answer, message)
	}
	body := map[string]any{
		"key": r.key, "action": r.action, "enabled": true, "debug": false,
		"sourceCode": fmt.Sprintf("export default async (context, data) => { await context.clients.axios.post(%q, data); return %s; };",
			rec.origin+"/record/"+r.key, result),
	}
	switch {
	case r.action == "SCHEDULED_EVENT":
		fire := time.Now().UTC().Add(90 * time.Second).Truncate(time.Minute)
		body["filterCriteria"] = map[string]any{"schedule": map[string]any{
			"cron": fmt.Sprintf("%d %d * * *", fire.Minute(), fire.Hour()), "timezone": "UTC",
		}}
	case len(r.repos) > 0:
		filter := map[string]any{"repoKeys": r.repos}
		if len(r.include) > 0 {
			filter["includePatterns"] = r.include
		}
		body["filterCriteria"] = map[string]any{"artifactFilterCriteria": filter}
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	if _, err := replicationFixtureRequest(w, http.MethodPost, "/worker/api/v1/workers", string(data), http.StatusCreated); err != nil {
		return fmt.Errorf("save %s: %w", r.key, err)
	}
	w.session().workers = append(w.session().workers, r)
	return nil
}

// recordingRan waits until the recording worker of action has run, for a
// step that must follow an after-action: AFTER_REPO_CREATE reads the
// repository's configuration when it runs, so the session waits for it
// before the repository is updated and deleted.
func (w *world) recordingRan(seconds int, action string) error {
	rec := w.session().recorder
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	for len(rec.of("qua-"+slug(action))) == 0 {
		if time.Now().After(deadline) {
			return fmt.Errorf("the %s worker did not run within %d s", action, seconds)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

// expiryFallsDue saves the recording BEFORE_TOKEN_EXPIRY worker and makes
// the access module's hourly sweep due now. The sweep reads nothing while
// no worker of the action is enabled, so saving the worker last keeps
// every token of the session for one sweep: a top of the hour passing
// earlier announces nothing, and one passing between the save and the
// nudge announces them all, leaving this sweep none. No API runs the
// sweep, which is what HOOK-08's own test calls directly in-process; the
// binary's scheduler admits it once its row's next fire is past, so the
// step moves that one column back to the last top of the hour: a fire of
// the sweep's own cron, from which the scheduler advances to the next one
// (a position off the cron, or with a fraction of a second, fails its
// advance and stops every schedule of the instance).
func (w *world) expiryFallsDue() error {
	s := w.session()
	if s.expiry == nil {
		return errors.New("the recording table has no BEFORE_TOKEN_EXPIRY row")
	}
	if err := w.saveWorker(*s.expiry, "PROCEED"); err != nil {
		return err
	}
	db, err := w.storeDB()
	if err != nil {
		return err
	}
	defer db.Close()
	res, err := db.ExecContext(w.t.Context(), fmt.Sprintf(
		"UPDATE schedules SET next_fire = %d WHERE kind = 'access:token-expiry' AND enabled = %s",
		time.Now().UTC().Truncate(time.Hour).UnixMicro(), w.sqlTrue()))
	if err != nil {
		return fmt.Errorf("make the expiry sweep due: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("make the expiry sweep due: %d rows, %v", n, err)
	}
	return nil
}

// everyRecordingRanOnce waits until every recording worker has posted,
// then until the workers are quiet, and checks that each posted exactly
// once a payload with the members of its action's catalogue sample and,
// where the table says, the value the session gave it.
func (w *world) everyRecordingRanOnce(seconds int) error {
	s := w.session()
	catalogue, err := w.loadCatalogue()
	if err != nil {
		return err
	}
	var recording []integratedWorker
	for _, r := range s.workers {
		if r.role == "recording" {
			recording = append(recording, r)
		}
	}
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	for {
		var missing []string
		for _, r := range recording {
			if len(s.recorder.of(r.key)) == 0 {
				missing = append(missing, r.action)
			}
		}
		if len(missing) == 0 {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("within %d s these workers did not run: %s%s", seconds, strings.Join(missing, ", "), w.serverWarnings())
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err := s.recorder.quiet(w.t.Context(), 5*time.Second, 60*time.Second); err != nil {
		return err
	}
	var errs []error
	for _, r := range recording {
		runs := s.recorder.of(r.key)
		if len(runs) != 1 {
			errs = append(errs, fmt.Errorf("%s ran %d times: %s", r.action, len(runs), compact(runs)))
			continue
		}
		members := make([]string, 0, len(runs[0]))
		for k := range runs[0] {
			members = append(members, k)
		}
		slices.Sort(members)
		if want := catalogue[r.action].members; !slices.Equal(members, want) {
			errs = append(errs, fmt.Errorf("%s's payload has %v, the catalogue's sample %v: %s", r.action, members, want, compact(runs)))
		}
		if err := checkPayload(runs[0], r.check); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w: %s", r.action, err, compact(runs)))
		}
	}
	return errors.Join(errs...)
}

// serverWarnings is the owner's last WARN and ERROR log lines, which say
// why a worker that should have run did not: a failed execution, a
// refused axios call, a schedule that was not updated.
func (w *world) serverWarnings() string {
	var lines []string
	for line := range strings.SplitSeq(w.stderr.String(), "\n") {
		if strings.Contains(line, `"level":"WARN"`) || strings.Contains(line, `"level":"ERROR"`) {
			lines = append(lines, line)
		}
	}
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	if len(lines) == 0 {
		return ""
	}
	return "; the server warned:\n" + strings.Join(lines, "\n")
}

// checkPayload checks one "path=value" (the value at a dotted path, as
// text) or "path" (present and not empty) against payload.
func checkPayload(payload map[string]any, check string) error {
	if check == "" {
		return nil
	}
	path, want, exact := strings.Cut(check, "=")
	var v any = payload
	for part := range strings.SplitSeq(strings.TrimSpace(path), ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: no member %q", path, part)
		}
		v = m[part]
	}
	got := ""
	switch t := v.(type) {
	case nil:
	case string:
		got = t
	default:
		b, _ := json.Marshal(t)
		got = string(b)
	}
	if exact && got != strings.TrimSpace(want) {
		return fmt.Errorf("%s is %q, want %q", path, got, strings.TrimSpace(want))
	}
	if !exact && (got == "" || got == "[]" || got == "{}") {
		return fmt.Errorf("%s is empty", path)
	}
	return nil
}

func compact(runs []map[string]any) string {
	b, _ := json.Marshal(runs)
	if len(b) > 2000 {
		return string(b[:2000]) + "…"
	}
	return string(b)
}

// recordingCoversMatrix checks the recording table against QUA-02's
// action matrix: one recording worker for each action it gives a
// producer test, and none for an action a later phase produces.
func (w *world) recordingCoversMatrix() error {
	raw, err := os.ReadFile(filepath.Join(repoRoot, "internal", "workers", "action_producers.json"))
	if err != nil {
		return err
	}
	var matrix struct {
		Actions []struct {
			Name  string `json:"name"`
			Phase string `json:"phase"`
		} `json:"actions"`
	}
	if err := json.Unmarshal(raw, &matrix); err != nil {
		return fmt.Errorf("the action matrix: %w", err)
	}
	var want, got []string
	for _, a := range matrix.Actions {
		if a.Phase == "" {
			want = append(want, a.Name)
		}
	}
	s := w.session()
	for _, r := range s.workers {
		if r.role == "recording" {
			got = append(got, r.action)
		}
	}
	if s.expiry != nil && !slices.Contains(got, s.expiry.action) {
		got = append(got, s.expiry.action)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		return fmt.Errorf("the recording workers' actions %v differ from the matrix's produced actions %v", got, want)
	}
	return nil
}

func (w *world) noDecoyRan() error {
	return w.noneRan("decoy")
}

func (w *world) noneRan(role string) error {
	s := w.session()
	var errs []error
	for _, r := range s.workers {
		if r.role == role {
			if runs := s.recorder.of(r.key); len(runs) > 0 {
				errs = append(errs, fmt.Errorf("%s ran %d times: %s", r.key, len(runs), compact(runs)))
			}
		}
	}
	return errors.Join(errs...)
}

// eachStoppingRanOnce checks that each stopping worker ran once: the
// operation it refused reached it, and nothing asked it again.
func (w *world) eachStoppingRanOnce() error {
	s := w.session()
	var errs []error
	for _, r := range s.workers {
		if r.role == "stopping" {
			if runs := s.recorder.of(r.key); len(runs) != 1 {
				errs = append(errs, fmt.Errorf("%s ran %d times: %s", r.key, len(runs), compact(runs)))
			}
		}
	}
	return errors.Join(errs...)
}

// sentinelsOnlyFor waits until the sentinels have run for the barrier,
// the item whose creation follows the refused operations and must reach
// the AFTER_CREATE sentinel, then until the workers are quiet, and checks
// that every sentinel run was for that item: no refused operation queued
// an after-action.
func (w *world) sentinelsOnlyFor(seconds int, id string) error {
	s := w.session()
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	for len(s.recorder.of("sentinel-after-create")) == 0 {
		if time.Now().After(deadline) {
			return fmt.Errorf("the AFTER_CREATE sentinel did not run for %s within %d s", id, seconds)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err := s.recorder.quiet(w.t.Context(), 5*time.Second, 60*time.Second); err != nil {
		return err
	}
	var errs []error
	for _, r := range s.workers {
		if r.role != "sentinel" {
			continue
		}
		for _, run := range s.recorder.of(r.key) {
			if err := checkPayload(run, "metadata.repoPath.id="+id); err != nil {
				errs = append(errs, fmt.Errorf("%s ran for something else than the barrier: %s", r.key, compact([]map[string]any{run})))
			}
		}
	}
	return errors.Join(errs...)
}

// storeDB opens the owner's database: the SQLite file in its data
// directory, or the PostgreSQL schema its DSN names.
func (w *world) storeDB() (*sql.DB, error) {
	if w.server == nil {
		return nil, errors.New("the registry is not running")
	}
	driver, dsn := "sqlite", ""
	for _, kv := range w.server.Env {
		if v, ok := strings.CutPrefix(kv, "ARTIFACTWEAVE_DATABASE_DRIVER="); ok && v != "" {
			driver = v
		}
		if v, ok := strings.CutPrefix(kv, "ARTIFACTWEAVE_DATABASE_DSN="); ok {
			dsn = v
		}
	}
	if driver == "postgres" {
		return postgres.OpenDB(dsn, postgres.Options{})
	}
	u := url.URL{Scheme: "file", Path: filepath.Join(w.dataDir, "artifactweave.db"), RawQuery: "_pragma=busy_timeout(10000)"}
	return sql.Open("sqlite", u.String())
}

// sqlTrue is the literal true of the owner's database.
func (w *world) sqlTrue() string {
	for _, kv := range w.server.Env {
		if kv == "ARTIFACTWEAVE_DATABASE_DRIVER=postgres" {
			return "TRUE"
		}
	}
	return "1"
}

// The module event stream and the after-action consumer, as
// internal/platform/outbox and internal/workers/core/afteraction name
// them.
const (
	eventStream    = "platform:events:v1"
	afterConsumer  = "workers.after-actions"
	afterRunKind   = "workers.run-after"
	catchUpTimeout = 60 * time.Second
)

// afterActionsCaughtUp waits until the after-action consumer has read
// every event committed so far. The consumer matches an event's workers
// when it reads it, so a worker saved while it lags would run for an
// event of the setup.
func (w *world) afterActionsCaughtUp() error {
	db, err := w.storeDB()
	if err != nil {
		return err
	}
	defer db.Close()
	deadline := time.Now().Add(catchUpTimeout)
	for {
		var behind int64
		err := db.QueryRowContext(w.t.Context(), fmt.Sprintf(
			`SELECT COUNT(*) FROM outbox_sequences s LEFT JOIN outbox_consumers c
			 ON c.origin = s.origin AND c.stream = s.stream AND c.consumer = '%s'
			 WHERE s.stream = '%s' AND COALESCE(c.acked_seq, 0) < s.last_seq`, afterConsumer, eventStream)).Scan(&behind)
		if err != nil {
			return fmt.Errorf("read the after-action consumer's position: %w", err)
		}
		if behind == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the after-action consumer did not catch up within %s", catchUpTimeout)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (w *world) eventPosition(db *sql.DB) (int64, error) {
	var seq int64
	err := db.QueryRowContext(w.t.Context(), fmt.Sprintf(
		"SELECT COALESCE(SUM(last_seq), 0) FROM outbox_sequences WHERE stream = '%s'", eventStream)).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("read the event stream's position: %w", err)
	}
	return seq, nil
}

func (w *world) noteEventStream() error {
	db, err := w.storeDB()
	if err != nil {
		return err
	}
	defer db.Close()
	w.session().events, err = w.eventPosition(db)
	return err
}

// eventStreamUnmoved checks that no event was committed since the
// position was noted and that no after-action is queued.
func (w *world) eventStreamUnmoved() error {
	db, err := w.storeDB()
	if err != nil {
		return err
	}
	defer db.Close()
	seq, err := w.eventPosition(db)
	if err != nil {
		return err
	}
	if seq != w.session().events {
		return fmt.Errorf("the event stream moved from %d to %d", w.session().events, seq)
	}
	var queued int64
	if err := db.QueryRowContext(w.t.Context(), fmt.Sprintf(
		"SELECT COUNT(*) FROM work_items WHERE kind = '%s'", afterRunKind)).Scan(&queued); err != nil {
		return fmt.Errorf("read the after-action queue: %w", err)
	}
	if queued != 0 {
		return fmt.Errorf("%d after-actions are queued", queued)
	}
	return nil
}

// peerHolds puts a file into the replication peer's repository.
func (w *world) peerHolds(repo, path, content string) error {
	if w.replicationPeer == nil {
		return errors.New("replication peer is not running")
	}
	_, err := replicationFixtureRequest(w.replicationPeer, http.MethodPut, "/artifactory/"+repo+"/"+path, content, http.StatusCreated)
	return err
}

// peerHasItem checks that the replication peer's repository has an item
// at path.
func (w *world) peerHasItem(repo, path string) error {
	if w.replicationPeer == nil {
		return errors.New("replication peer is not running")
	}
	_, err := replicationFixtureRequest(w.replicationPeer, http.MethodGet, "/artifactory/api/storage/"+repo+"/"+path, "", http.StatusOK)
	return err
}

// peerLacks checks that the replication peer's repository has no item at
// path, file or folder.
func (w *world) peerLacks(repo, path string) error {
	if w.replicationPeer == nil {
		return errors.New("replication peer is not running")
	}
	_, err := replicationFixtureRequest(w.replicationPeer, http.MethodGet, "/artifactory/api/storage/"+repo+"/"+path, "", http.StatusNotFound)
	return err
}

// peerLacksProperty checks that an item of the replication peer has no
// property key.
func (w *world) peerLacksProperty(repo, key, path string) error {
	if w.replicationPeer == nil {
		return errors.New("replication peer is not running")
	}
	body, err := replicationFixtureRequest(w.replicationPeer, http.MethodGet, "/artifactory/api/storage/"+repo+"/"+path+"?properties", "", http.StatusOK)
	if err != nil {
		// An item without properties answers 404 to ?properties.
		_, err2 := replicationFixtureRequest(w.replicationPeer, http.MethodGet, "/artifactory/api/storage/"+repo+"/"+path, "", http.StatusOK)
		return err2
	}
	var props struct {
		Properties map[string][]string `json:"properties"`
	}
	if err := json.Unmarshal(body, &props); err != nil {
		return err
	}
	if _, ok := props.Properties[key]; ok {
		return fmt.Errorf("%s/%s on the peer has property %s: %s", repo, path, key, body)
	}
	return nil
}
