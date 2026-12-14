package acceptance

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const workerRemoteDownloadAction = "BEFORE_REMOTE_DOWNLOAD"

type workerRemoteDownloadTarget struct {
	worker, repository, upstreamPath string
}

var (
	focusedRemoteDownload    = workerRemoteDownloadTarget{"guard", "hooked-remote", "/blocked.tgz"}
	integratedRemoteDownload = workerRemoteDownloadTarget{"stop-before-remote-download", "qua-remote", "/stop/download/x.bin"}
)

type workerRemoteDownloadProof struct {
	target        workerRemoteDownloadTarget
	logStart      int
	commandLog    int
	elapsed       time.Duration
	exitCode      string
	recorder      *workerRecorder
	postsBefore   int
	refusalMarker string
}

func (w *world) runBlockedRemoteDownload(args string) error {
	// Deployment activates the pool. Include its stderr window in case
	// a helper fails to start before the download command starts.
	return w.runRemoteDownloadProof(args, focusedRemoteDownload, w.commandLog, nil)
}

func (w *world) runIntegratedRemoteDownload(args string) error {
	return w.runRemoteDownloadProof(args, integratedRemoteDownload, len(w.stderr.String()), w.session().recorder)
}

func (w *world) runRemoteDownloadProof(args string, target workerRemoteDownloadTarget, logStart int, recorder *workerRecorder) error {
	proof := &w.blockedRemoteDownload
	*proof = workerRemoteDownloadProof{
		target: target, logStart: logStart, recorder: recorder,
		exitCode: "unavailable", refusalMarker: "unavailable",
	}
	if recorder != nil {
		proof.postsBefore = recorder.count(target.worker)
	}
	started := time.Now()
	err := w.runJF(args)
	proof.commandLog = w.commandLog
	proof.elapsed = time.Since(started)
	if err == nil {
		proof.exitCode = strconv.Itoa(w.lastRC)
		if recorder != nil {
			proof.refusalMarker = strconv.FormatBool(strings.Contains(string(w.body), stopMessage(workerRemoteDownloadAction)))
		}
	}
	return err
}

func (w *world) blockedRemoteDownloadFails() error {
	if w.lastRC != 0 {
		return nil
	}
	return errors.New("the command succeeded")
}

func (w *world) reportBlockedRemoteDownload(err error, cleanup time.Duration) {
	proof := w.blockedRemoteDownload
	if err == nil || proof.elapsed == 0 || proof.commandLog != w.commandLog {
		return
	}
	// The server has stopped and exec has drained stderr. A successful
	// download can finish at the client before its access record is written.
	var recorderEvidence string
	if proof.recorder != nil {
		// The script posts before returning its decision, so a post only
		// indicates how far the script got.
		recorderEvidence = fmt.Sprintf(", recorder posts=%d, jf refusal marker=%s",
			proof.recorder.count(proof.target.worker)-proof.postsBefore, proof.refusalMarker)
	}
	w.t.Logf("BEFORE_REMOTE_DOWNLOAD blocked download proof failed: jf exit=%s, jf=%s, cleanup=%s, upstream HEAD=%d GET=%d%s, events=%v",
		proof.exitCode,
		proof.elapsed.Round(time.Millisecond),
		cleanup.Round(time.Millisecond),
		w.remote.Count(http.MethodHead, proof.target.upstreamPath),
		w.remote.Count(http.MethodGet, proof.target.upstreamPath),
		recorderEvidence,
		workerRemoteDownloadEvents(w.stderr.String()[proof.logStart:], proof.target),
	)
}

type workerRemoteLogRecord struct {
	Msg, Logger, Method, Path string
	Worker, Action, Message   string
	Error                     string
	ErrorCode                 string `json:"error_code"`
	Status                    int
	Duration                  time.Duration
}

// workerRemoteDownloadEvents projects only fixed labels and numeric evidence
// from this fixture's request and execution logs. Keep free-form fields private.
func workerRemoteDownloadEvents(log string, target workerRemoteDownloadTarget) []string {
	const limit = 12
	requestPath := "/artifactory/" + target.repository + target.upstreamPath
	events := make([]string, 0, limit)
	for line := range strings.Lines(log) {
		var rec workerRemoteLogRecord
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		var event string
		switch rec.Logger {
		case "artifactweave.http":
			path, _, _ := strings.Cut(rec.Path, ";")
			if rec.Msg == "request" && path == requestPath &&
				(rec.Method == http.MethodHead || rec.Method == http.MethodGet) {
				event = fmt.Sprintf("%s=%d (%s)", rec.Method, rec.Status, rec.Duration.Round(time.Microsecond))
			}
		case "artifactweave.workers":
			event = workerRemoteDownloadLogEvent(rec, target.worker)
		}
		if event == "" {
			continue
		}
		if len(events) == limit {
			return append(events, "further events omitted")
		}
		events = append(events, event)
	}
	return events
}

func workerRemoteDownloadLogEvent(rec workerRemoteLogRecord, worker string) string {
	switch rec.Msg {
	case "worker-host helper failed to start":
		return "helper start failed"
	case "worker-host helpers failed to start; queued executions fail with WORKER_KILLED":
		return "helper starts exhausted"
	case "worker-host helper sent no result by the deadline; killing it":
		return "helper execution deadline exceeded"
	case "worker-host helper sent no result after a breach; killing it":
		return "helper did not stop after execution limit breach"
	case "worker-host helper ended during an execution":
		return "helper exited during execution"
	case "worker-host helper sent an unexpected frame; killing it":
		return "helper protocol failed"
	case "worker sandbox activation not updated":
		return "sandbox activation failed"
	case "worker gate index not refreshed":
		return "gate index refresh failed"
	}
	if rec.Worker != worker {
		return ""
	}
	switch {
	case rec.Msg == "worker console" && rec.Message == "remote download proof: STOP":
		return "script decision=STOP"
	case rec.Msg == "worker console" && rec.Message == "remote download proof: PROCEED":
		return "script decision=PROCEED"
	case rec.Action == workerRemoteDownloadAction:
		switch rec.Msg {
		case "before-action worker failed; the operation proceeds":
			return workerRemoteDownloadErrorCode(rec.ErrorCode)
		case "before-action worker did not decide; the operation proceeds":
			if strings.HasSuffix(rec.Error, ": Worker waited for too long in the queue") {
				return "worker error=WORKER_QUEUE_TIMEOUT"
			}
			return "worker did not decide"
		case "worker not run: its action requires a repository filter":
			return "worker repository filter missing"
		}
	}
	return ""
}

func workerRemoteDownloadErrorCode(code string) string {
	switch code {
	case "WORKER_MEMORY_LIMIT", "WORKER_CPU_LIMIT", "WORKER_EXECUTION_TIMEOUT", "WORKER_QUEUE_TIMEOUT",
		"WORKER_KILLED", "WORKER_FLOATING_PROMISE", "WORKER_SCRIPT_ERROR", "WORKER_PAYLOAD_TOO_LARGE":
		return "worker error=" + code
	default:
		return "worker failed with an unrecognized code"
	}
}

func TestAccWorkerRemoteDownloadEvidenceProjection(t *testing.T) {
	const httpRecord = `{"logger":"artifactweave.http","msg":"request","method":"GET","path":"/artifactory/hooked-remote/blocked.tgz;private","status":200,"duration":20110000000,"user":"redact-this","body":"redact-this"}`
	const stopRecord = `{"logger":"artifactweave.workers","msg":"worker console","worker":"guard","message":"remote download proof: STOP","trace_id":"redact-this"}`
	const proceedRecord = `{"logger":"artifactweave.workers","msg":"worker console","worker":"guard","message":"remote download proof: PROCEED"}`
	const timeoutRecord = `{"logger":"artifactweave.workers","msg":"before-action worker failed; the operation proceeds","worker":"guard","action":"BEFORE_REMOTE_DOWNLOAD","error_code":"WORKER_EXECUTION_TIMEOUT","error":"redact-this"}`
	const unknownError = `{"logger":"artifactweave.workers","msg":"before-action worker failed; the operation proceeds","worker":"guard","action":"BEFORE_REMOTE_DOWNLOAD","error_code":"redact-this"}`
	const arbitraryConsole = `{"logger":"artifactweave.workers","msg":"worker console","worker":"guard","message":"redact-this"}`
	const otherFile = `{"logger":"artifactweave.http","msg":"request","method":"GET","path":"/artifactory/hooked-remote/allowed.tgz","status":200}`
	log := strings.Join([]string{stopRecord, proceedRecord, arbitraryConsole, otherFile, timeoutRecord, unknownError, httpRecord}, "\n")
	got := strings.Join(workerRemoteDownloadEvents(log, focusedRemoteDownload), "; ")
	const want = "script decision=STOP; script decision=PROCEED; worker error=WORKER_EXECUTION_TIMEOUT; worker failed with an unrecognized code; GET=200 (20.11s)"
	if got != want {
		t.Fatalf("expected only the blocked download's bounded evidence, got %q", got)
	}
	events := workerRemoteDownloadEvents(strings.Repeat(httpRecord+"\n", 100), focusedRemoteDownload)
	if len(events) != 13 || events[12] != "further events omitted" {
		t.Fatalf("expected 12 events and an omission marker, got %v", events)
	}
}

func TestAccIntegratedRemoteDownloadEvidenceProjection(t *testing.T) {
	const log = `
{"logger":"artifactweave.workers","msg":"before-action worker failed; the operation proceeds","worker":"guard","action":"BEFORE_REMOTE_DOWNLOAD","error_code":"WORKER_EXECUTION_TIMEOUT"}
{"logger":"artifactweave.workers","msg":"before-action worker failed; the operation proceeds","worker":"stop-before-remote-download","action":"BEFORE_REMOTE_INFO","error_code":"WORKER_EXECUTION_TIMEOUT"}
{"logger":"artifactweave.http","msg":"request","method":"GET","path":"/artifactory/qua-local/stop/download/x.bin","status":403}
{"logger":"artifactweave.workers","msg":"before-action worker failed; the operation proceeds","worker":"stop-before-remote-download","action":"BEFORE_REMOTE_DOWNLOAD","error_code":"WORKER_SCRIPT_ERROR","error":"redact-this"}
{"logger":"artifactweave.http","msg":"request","method":"GET","path":"/artifactory/qua-remote/stop/download/x.bin;private","status":200,"duration":1000000,"user":"redact-this","body":"redact-this"}
`
	got := strings.Join(workerRemoteDownloadEvents(log, integratedRemoteDownload), "; ")
	const want = "worker error=WORKER_SCRIPT_ERROR; GET=200 (1ms)"
	if got != want {
		t.Fatalf("expected only the integrated download's bounded evidence, got %q", got)
	}
}

func TestAccRemoteDownloadEvidenceInvocationFailure(t *testing.T) {
	// Fail before runJF replaces the previous command's result.
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	w := &world{
		t: t, lastRC: 17, body: []byte(stopMessage(workerRemoteDownloadAction)),
		integrated: &integrated{recorder: &workerRecorder{}},
	}
	if err := w.runIntegratedRemoteDownload(""); err == nil {
		t.Fatal("expected jf setup to fail")
	}
	proof := w.blockedRemoteDownload
	if proof.exitCode != "unavailable" || proof.refusalMarker != "unavailable" {
		t.Fatalf("failed invocation reported exit %s and refusal marker %s", proof.exitCode, proof.refusalMarker)
	}
}
