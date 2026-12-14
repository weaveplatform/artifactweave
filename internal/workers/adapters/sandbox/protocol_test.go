package sandbox

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

func sampleMessages() []Message {
	at := time.Date(2026, 12, 7, 10, 0, 0, 123, time.UTC)
	return []Message{
		&Load{Hash: "abc", JS: "(function(){ return {}; })(); // ü"},
		&Run{
			ExecutionID: "e1",
			Hash:        "abc",
			Data:        json.RawMessage(`{"x":1}`),
			Limits: Limits{
				CallTimeout: 5 * time.Second,
				Deadline:    at,
				MemoryLimit: 64 << 20,
				CPULimit:    time.Second,
			},
			Context: RunContext{
				BaseURL:    "https://registry.example.test",
				Action:     "BEFORE_DOWNLOAD",
				Debug:      true,
				Properties: map[string]string{"p": "v"},
				State:      map[string]string{"k": "v"},
			},
		},
		&Reply{ExecutionID: "e1", CallID: 7, Value: json.RawMessage(`[1,"a"]`)},
		&Reply{ExecutionID: "e1", CallID: 8, Error: "refused"},
		&Shutdown{},
		&Ready{Version: "1.2.3", Pid: 42},
		&NeedProgram{ExecutionID: "e1", Hash: "abc"},
		&Call{ExecutionID: "e1", CallID: 7, Service: "echo", Method: "async", Args: json.RawMessage(`[1]`)},
		&Breach{ExecutionID: "e1", Kind: BreachMemory},
		&Result{
			ExecutionID:  "e1",
			Value:        json.RawMessage(`{"echo":1}`),
			Logs:         []LogEntry{{Level: "log", Message: `a {"b":1}`, Time: at}},
			ErrorCode:    CodeScriptError,
			ErrorMessage: "x",
			CPU:          1500 * time.Millisecond,
			PeakHeap:     1 << 20,
			StagedState:  map[string]string{"k": "w"},
		},
	}
}

func TestUnitProtocolFramesRoundTrip(t *testing.T) {
	messages := sampleMessages()
	r, w := io.Pipe()
	go func() {
		for _, m := range messages {
			if err := WriteFrame(w, m); err != nil {
				w.CloseWithError(err)
				return
			}
		}
		_ = w.Close()
	}()
	for _, want := range messages {
		got, err := ReadFrame(r)
		if err != nil {
			t.Fatalf("read %s frame: %v", want.FrameType(), err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("round trip of %s frame:\n got %#v\nwant %#v", want.FrameType(), got, want)
		}
	}
	if _, err := ReadFrame(r); !errors.Is(err, io.EOF) {
		t.Fatalf("read past the last frame = %v, want io.EOF", err)
	}
}

func TestUnitProtocolFrameLayout(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, Shutdown{}); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "\x00\x00\x00\x13"+`{"type":"shutdown"}`; got != want {
		t.Fatalf("Shutdown frame = %q, want %q", got, want)
	}
	buf.Reset()
	if err := WriteFrame(&buf, Ready{Version: "v", Pid: 1}); err != nil {
		t.Fatal(err)
	}
	body := buf.Bytes()[frameHeader:]
	if n := binary.BigEndian.Uint32(buf.Bytes()); int(n) != len(body) {
		t.Fatalf("length prefix %d, body %d bytes", n, len(body))
	}
	if got, want := string(body), `{"type":"ready","version":"v","pid":1}`; got != want {
		t.Fatalf("Ready body = %s, want %s", got, want)
	}
}

func TestUnitProtocolRefusesOversizedFrame(t *testing.T) {
	// A writer refuses a body over MaxFrame and writes nothing.
	var buf bytes.Buffer
	err := WriteFrame(&buf, Load{Hash: "h", JS: strings.Repeat("a", MaxFrame)})
	if !errors.Is(err, ErrProtocol) || buf.Len() != 0 {
		t.Fatalf("WriteFrame of an oversized Load = %v with %d bytes written, want ErrProtocol and none", err, buf.Len())
	}
	// A body of exactly MaxFrame passes.
	js := strings.Repeat("a", MaxFrame-len(`{"type":"load","hash":"h","js":""}`))
	if err := WriteFrame(&buf, Load{Hash: "h", JS: js}); err != nil {
		t.Fatalf("WriteFrame of a MaxFrame body: %v", err)
	}
	if m, err := ReadFrame(&buf); err != nil || m.(*Load).JS != js {
		t.Fatalf("ReadFrame of a MaxFrame body: %v", err)
	}
	// A reader refuses a length over MaxFrame before it reads the body.
	r, w := io.Pipe()
	go func() {
		var head [frameHeader]byte
		binary.BigEndian.PutUint32(head[:], MaxFrame+1)
		_, _ = w.Write(head[:])
	}()
	if _, err := ReadFrame(r); !errors.Is(err, ErrProtocol) {
		t.Fatalf("ReadFrame of a %d-byte length = %v, want ErrProtocol", MaxFrame+1, err)
	}
}

func frame(body string) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(len(body))) //nolint:gosec // short test bodies
	return append(b, body...)
}

func malformedFrames() map[string][]byte {
	return map[string][]byte{
		"partial length": {0, 0},
		"partial body":   frame(`{"type":"shutdown"}`)[:10],
		"not JSON":       frame(`{"type":`),
		"not an object":  frame(`[1]`),
		"no type":        frame(`{}`),
		"unknown type":   frame(`{"type":"exec"}`),
		"wrong member":   frame(`{"type":"run","execution_id":5}`),
	}
}

func TestUnitProtocolRefusesMalformedFrames(t *testing.T) {
	for name, in := range malformedFrames() {
		t.Run(name, func(t *testing.T) {
			if _, err := ReadFrame(bytes.NewReader(in)); !errors.Is(err, ErrProtocol) {
				t.Fatalf("ReadFrame = %v, want ErrProtocol", err)
			}
		})
	}
	if _, err := ReadFrame(bytes.NewReader(nil)); !errors.Is(err, io.EOF) || errors.Is(err, ErrProtocol) {
		t.Fatalf("ReadFrame at the end = %v, want io.EOF alone", err)
	}
	var buf bytes.Buffer
	if err := WriteFrame(&buf, Shutdown{}); err != nil {
		t.Fatal(err)
	}
	buf.Truncate(frameHeader)
	if _, err := ReadFrame(&buf); !errors.Is(err, ErrProtocol) || !errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		t.Fatalf("end of input inside a frame = %v, want protocol error with unexpected EOF", err)
	}
}

func TestUnitHelperMessageLifecycle(t *testing.T) {
	t.Parallel()
	run := Run{ExecutionID: "current", Hash: "program"}
	need := &NeedProgram{ExecutionID: run.ExecutionID, Hash: run.Hash}
	call := &Call{ExecutionID: run.ExecutionID, CallID: 1}
	later := &Call{ExecutionID: run.ExecutionID, CallID: 3}
	breach := &Breach{ExecutionID: run.ExecutionID, Kind: BreachCPU}
	result := &Result{ExecutionID: run.ExecutionID}
	for _, tc := range []struct {
		name    string
		valid   []Message
		refused Message
	}{
		{"result only", []Message{result}, nil},
		{"multiple calls after reload", []Message{need, call, later, result}, nil},
		{"limit on final measurement", []Message{&Result{ExecutionID: run.ExecutionID, ErrorCode: CodeMemoryLimit}}, nil},
		{"limit after call", []Message{call, breach, &Result{ExecutionID: run.ExecutionID, ErrorCode: CodeCPULimit}}, nil},
		{"another execution requests program", nil, &NeedProgram{ExecutionID: "other", Hash: run.Hash}},
		{"another program", nil, &NeedProgram{ExecutionID: run.ExecutionID, Hash: "other"}},
		{"repeated program request", []Message{need}, need},
		{"program request after call", []Message{call}, need},
		{"another execution calls", nil, &Call{ExecutionID: "other", CallID: 1}},
		{"zero call ID", nil, &Call{ExecutionID: run.ExecutionID}},
		{"repeated call ID", []Message{call}, call},
		{"decreasing call ID", []Message{later}, call},
		{"another execution breaches", nil, &Breach{ExecutionID: "other", Kind: BreachCPU}},
		{"unknown limit", nil, &Breach{ExecutionID: run.ExecutionID, Kind: "unknown"}},
		{"repeated breach", []Message{breach}, breach},
		{"call after breach", []Message{breach}, call},
		{"program request after breach", []Message{breach}, need},
		{"success after breach", []Message{breach}, result},
		{"value with breached result", []Message{breach}, &Result{ExecutionID: run.ExecutionID, ErrorCode: CodeCPULimit, Value: json.RawMessage("1")}},
		{"different limit after breach", []Message{breach}, &Result{ExecutionID: run.ExecutionID, ErrorCode: CodeMemoryLimit}},
		{"another execution finishes", nil, &Result{ExecutionID: "other"}},
		{"late ready", nil, &Ready{}},
		{"server message", nil, &Reply{ExecutionID: run.ExecutionID}},
		{"call after result", []Message{result}, call},
		{"repeated result", []Message{result}, result},
	} {
		t.Run(tc.name, func(t *testing.T) {
			messages := helperMessages{run: &run}
			for _, m := range tc.valid {
				if !messages.accept(m) {
					t.Fatalf("refused valid %s", m.FrameType())
				}
			}
			if tc.refused != nil && messages.accept(tc.refused) {
				t.Fatalf("accepted unexpected %s", tc.refused.FrameType())
			}
		})
	}
}

// failWriter fails every write.
type failWriter struct{}

var errWrite = errors.New("pipe closed")

func (failWriter) Write([]byte) (int, error) { return 0, errWrite }

// badMessage cannot be encoded.
type badMessage struct {
	C chan int `json:"c"`
}

func (badMessage) FrameType() string { return "bad" }

func TestUnitProtocolWriteErrors(t *testing.T) {
	if err := WriteFrame(failWriter{}, Shutdown{}); !errors.Is(err, errWrite) {
		t.Fatalf("WriteFrame to a failing writer = %v, want its error", err)
	}
	if err := WriteFrame(io.Discard, badMessage{}); err == nil || errors.Is(err, ErrProtocol) {
		t.Fatalf("WriteFrame of an unencodable message = %v, want an encoding error", err)
	}
}

func TestUnitErrorForGivesJFrogMessages(t *testing.T) {
	for code, want := range map[string]string{
		CodeMemoryLimit:      "Worker used too much memory",
		CodeCPULimit:         "Worker used too much cpu time",
		CodeExecutionTimeout: "Worker execution timeout",
		CodeQueueTimeout:     "Worker waited for too long in the queue",
		CodeKilled:           "The worker has been killed unexpectedly",
		CodeFloatingPromise:  "Floating promises are not allowed. Make sure to await all promises",
		CodeScriptError:      "",
		CodePayloadTooLarge:  "",
		"WORKER_UNKNOWN":     "",
	} {
		if c, m := ErrorFor(code); c != code || m != want {
			t.Errorf("ErrorFor(%s) = (%s, %q), want (%s, %q)", code, c, m, code, want)
		}
	}
	for kind, want := range map[string]string{
		BreachMemory: CodeMemoryLimit,
		BreachCPU:    CodeCPULimit,
		BreachTime:   CodeExecutionTimeout,
		"other":      CodeKilled,
	} {
		if got := (Breach{Kind: kind}).Code(); got != want {
			t.Errorf("Breach{%s}.Code() = %s, want %s", kind, got, want)
		}
	}
}
