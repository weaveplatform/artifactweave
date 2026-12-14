package acceptance

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

const workerRemoteBlockedArtifact = "/blocked.tgz"

type workerRemoteDownloadProof struct {
	logStart   int
	commandLog int
	elapsed    time.Duration
}

func (w *world) runBlockedRemoteDownload(args string) error {
	proof := &w.blockedRemoteDownload
	// Deployment activates the pool. Include its stderr window in case
	// a helper fails to start before the download command starts.
	proof.logStart = w.commandLog
	started := time.Now()
	err := w.runJF(args)
	proof.commandLog = w.commandLog
	proof.elapsed = time.Since(started)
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
	w.t.Logf("BEFORE_REMOTE_DOWNLOAD blocked download proof failed: jf exit=%d, jf=%s, cleanup=%s, upstream HEAD=%d GET=%d, events=%v",
		w.lastRC,
		proof.elapsed.Round(time.Millisecond),
		cleanup.Round(time.Millisecond),
		w.remote.Count(http.MethodHead, workerRemoteBlockedArtifact),
		w.remote.Count(http.MethodGet, workerRemoteBlockedArtifact),
		workerRemoteDownloadEvents(w.stderr.String()[proof.logStart:]),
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
func workerRemoteDownloadEvents(log string) []string {
	const limit = 12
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
			if rec.Msg == "request" && path == "/artifactory/hooked-remote"+workerRemoteBlockedArtifact &&
				(rec.Method == http.MethodHead || rec.Method == http.MethodGet) {
				event = fmt.Sprintf("%s=%d (%s)", rec.Method, rec.Status, rec.Duration.Round(time.Microsecond))
			}
		case "artifactweave.workers":
			event = workerRemoteDownloadLogEvent(rec)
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

func workerRemoteDownloadLogEvent(rec workerRemoteLogRecord) string {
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
	if rec.Worker != "guard" {
		return ""
	}
	switch {
	case rec.Msg == "worker console" && rec.Message == "remote download proof: STOP":
		return "script decision=STOP"
	case rec.Msg == "worker console" && rec.Message == "remote download proof: PROCEED":
		return "script decision=PROCEED"
	case rec.Action == "BEFORE_REMOTE_DOWNLOAD":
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
	got := strings.Join(workerRemoteDownloadEvents(log), "; ")
	const want = "script decision=STOP; script decision=PROCEED; worker error=WORKER_EXECUTION_TIMEOUT; worker failed with an unrecognized code; GET=200 (20.11s)"
	if got != want {
		t.Fatalf("expected only the blocked download's bounded evidence, got %q", got)
	}
	events := workerRemoteDownloadEvents(strings.Repeat(httpRecord+"\n", 100))
	if len(events) != 13 || events[12] != "further events omitted" {
		t.Fatalf("expected 12 events and an omission marker, got %v", events)
	}
}
