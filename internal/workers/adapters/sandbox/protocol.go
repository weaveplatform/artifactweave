package sandbox

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// MaxFrame bounds a frame's JSON body in bytes. Within it, RT-03 limits Run
// data and Result values to 100 KiB and a Load carries one compiled program,
// so the cap is what bounds a Reply: the most a context call can return to a
// script (RT-04 answers a larger response body with an error).
const MaxFrame = 8 << 20

// frameHeader is the size of a frame's length prefix, a big-endian uint32.
const frameHeader = 4

// The exit codes of a worker-host helper that ends without a Result. The pool
// (RT-03) maps ExitProtocol, like any other unexpected exit, to
// CodeKilled, and ExitMemory to CodeMemoryLimit.
const (
	// ExitProtocol ends a helper that read a frame it cannot decode, one over
	// MaxFrame, a type it does not accept or one out of order.
	ExitProtocol = 3
	// ExitMemory ends a helper whose live heap reached its baseline plus
	// twice the memory limit: the interrupt did not stop the script in time.
	ExitMemory = 4
)

// ErrProtocol reports a frame that breaks the protocol. Every error ReadFrame
// and WriteFrame return for a bad frame matches it with errors.Is; a clean end
// of the stream at a frame boundary is io.EOF instead.
var ErrProtocol = errors.New("worker-host protocol error")

// The frame types, the value of every frame's "type" member.
const (
	// Server to helper.
	TypeLoad     = "load"
	TypeRun      = "run"
	TypeReply    = "reply"
	TypeShutdown = "shutdown"
	// Helper to server.
	TypeReady       = "ready"
	TypeNeedProgram = "need_program"
	TypeCall        = "call"
	TypeBreach      = "breach"
	TypeResult      = "result"
)

// Message is one frame's content. Each type below is one frame type.
type Message interface {
	// FrameType returns the value of the frame's "type" member.
	FrameType() string
}

// Load gives a helper a compiled program, which it caches by Hash.
type Load struct {
	Hash string `json:"hash"`
	// JS is model.Program.JS as a string, so the frame carries the program's
	// UTF-8 as it is rather than a third larger in base64.
	JS string `json:"js"`
}

// Run starts one execution of the program cached under Hash. A helper that
// does not hold the program answers NeedProgram.
type Run struct {
	ExecutionID string          `json:"execution_id"`
	Hash        string          `json:"hash"`
	Data        json.RawMessage `json:"data,omitempty"`
	Limits      Limits          `json:"limits"`
	Context     RunContext      `json:"context"`
}

// Limits are one execution's limits. Each Run carries them, so a helper
// holds no configuration.
type Limits struct {
	// CallTimeout bounds each contiguous run of JavaScript: the call into
	// the default export and each continuation after an await.
	CallTimeout time.Duration `json:"call_timeout"`
	// Deadline ends the whole execution, time spent awaiting included.
	Deadline time.Time `json:"deadline"`
	// MemoryLimit bounds the growth of the helper's live heap in bytes.
	MemoryLimit int64 `json:"memory_limit"`
	// CPULimit bounds the helper's process CPU time during the execution.
	CPULimit time.Duration `json:"cpu_limit"`
}

// RunContext is what the script's context object is built from.
type RunContext struct {
	BaseURL    string            `json:"base_url,omitempty"`
	Action     string            `json:"action,omitempty"`
	Debug      bool              `json:"debug,omitempty"`
	Properties map[string]string `json:"properties,omitempty"`
	State      map[string]string `json:"state,omitempty"`
}

// Reply answers a Call: Value on success, Error otherwise.
type Reply struct {
	ExecutionID string          `json:"execution_id"`
	CallID      uint64          `json:"call_id"`
	Value       json.RawMessage `json:"value,omitempty"`
	Error       string          `json:"error,omitempty"`
}

// Shutdown asks an idle helper to exit with code 0.
type Shutdown struct{}

// Ready is a helper's first frame.
type Ready struct {
	Version string `json:"version"`
	Pid     int    `json:"pid"`
}

// NeedProgram answers a Run whose program the helper does not hold; the
// server sends Load and the Run again.
type NeedProgram struct {
	ExecutionID string `json:"execution_id"`
	Hash        string `json:"hash"`
}

// Call asks the server for a context service on the script's behalf. Args
// is a JSON array of the call's arguments.
type Call struct {
	ExecutionID string          `json:"execution_id"`
	CallID      uint64          `json:"call_id"`
	Service     string          `json:"service"`
	Method      string          `json:"method"`
	Args        json.RawMessage `json:"args,omitempty"`
}

// The kinds of limit a Breach reports.
const (
	BreachMemory = "memory"
	BreachCPU    = "cpu"
	BreachTime   = "time"
)

// Breach tells the server that a limit interrupted the execution. A Result
// follows unless the helper is stuck, which RT-03 detects by its absence.
type Breach struct {
	ExecutionID string `json:"execution_id"`
	Kind        string `json:"kind"`
}

// Code returns the error code of the breach's kind, CodeKilled for a kind
// this version does not define.
func (b Breach) Code() string {
	switch b.Kind {
	case BreachMemory:
		return CodeMemoryLimit
	case BreachCPU:
		return CodeCPULimit
	case BreachTime:
		return CodeExecutionTimeout
	}
	return CodeKilled
}

// Result ends an execution. ErrorCode is empty on success.
type Result struct {
	ExecutionID  string          `json:"execution_id"`
	Value        json.RawMessage `json:"value,omitempty"`
	Logs         []LogEntry      `json:"logs,omitempty"`
	ErrorCode    string          `json:"error_code,omitempty"`
	ErrorMessage string          `json:"error_message,omitempty"`
	// CPU is the helper's process CPU time during the execution, garbage
	// collection included.
	CPU time.Duration `json:"cpu"`
	// PeakHeap is the largest growth of live heap above the execution's
	// baseline that a collection in the helper measured, in bytes: the
	// watchdog's collections once heap passes the cap, less what was
	// allocated while each ran, and the one when the script stops.
	PeakHeap int64 `json:"peak_heap"`
	// StagedState is the whole worker state as the script left it, the
	// Run's state changed by context.state; none, after decoding, is an
	// empty state. EXE-01 replaces the saved state with it only when the
	// execution succeeds.
	StagedState map[string]string `json:"staged_state,omitempty"`
}

// LogEntry is one console call.
type LogEntry struct {
	Level   string    `json:"level"`
	Message string    `json:"message"`
	Time    time.Time `json:"time"`
}

// helperMessages follows one Run, including its single cache-miss retry.
// Only the pool goroutine serving that Run advances the sequence.
type helperMessages struct {
	run      *Run
	started  bool
	finished bool
	lastCall uint64
	breach   string
}

func (s *helperMessages) accept(m Message) bool {
	if s.finished {
		return false
	}
	switch m := m.(type) {
	case *NeedProgram:
		if s.started || m.ExecutionID != s.run.ExecutionID || m.Hash != s.run.Hash {
			return false
		}
	case *Call:
		// The VM goroutine assigns IDs in order. A call that could not
		// fit a frame may have consumed an ID without sending it.
		if s.breach != "" || m.ExecutionID != s.run.ExecutionID || m.CallID <= s.lastCall {
			return false
		}
		s.lastCall = m.CallID
	case *Breach:
		if s.breach != "" || m.ExecutionID != s.run.ExecutionID || m.Code() == CodeKilled {
			return false
		}
		s.breach = m.Kind
	case *Result:
		if m.ExecutionID != s.run.ExecutionID {
			return false
		}
		if s.breach != "" && (m.ErrorCode != (Breach{Kind: s.breach}).Code() || len(m.Value) != 0) {
			return false
		}
		s.finished = true
	default:
		return false
	}
	s.started = true
	return true
}

// FrameType implements Message.
func (Load) FrameType() string { return TypeLoad }

// FrameType implements Message.
func (Run) FrameType() string { return TypeRun }

// FrameType implements Message.
func (Reply) FrameType() string { return TypeReply }

// FrameType implements Message.
func (Shutdown) FrameType() string { return TypeShutdown }

// FrameType implements Message.
func (Ready) FrameType() string { return TypeReady }

// FrameType implements Message.
func (NeedProgram) FrameType() string { return TypeNeedProgram }

// FrameType implements Message.
func (Call) FrameType() string { return TypeCall }

// FrameType implements Message.
func (Breach) FrameType() string { return TypeBreach }

// FrameType implements Message.
func (Result) FrameType() string { return TypeResult }

// newMessage returns a pointer to the zero message of type t, or nil.
func newMessage(t string) Message {
	switch t {
	case TypeLoad:
		return &Load{}
	case TypeRun:
		return &Run{}
	case TypeReply:
		return &Reply{}
	case TypeShutdown:
		return &Shutdown{}
	case TypeReady:
		return &Ready{}
	case TypeNeedProgram:
		return &NeedProgram{}
	case TypeCall:
		return &Call{}
	case TypeBreach:
		return &Breach{}
	case TypeResult:
		return &Result{}
	}
	return nil
}

// WriteFrame writes m as one frame: the body's length as a big-endian uint32,
// then a JSON object holding m's fields and its "type". It writes the frame
// with a single Write, so writers that share w only need to serialise their
// calls. A body over MaxFrame is not written and matches ErrProtocol.
func WriteFrame(w io.Writer, m Message) error {
	fields, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("encode %s frame: %w", m.FrameType(), err)
	}
	head, err := json.Marshal(m.FrameType())
	if err != nil {
		return fmt.Errorf("encode %s frame: %w", m.FrameType(), err)
	}
	// fields is a JSON object; the type is spliced in as its first member.
	var body bytes.Buffer
	body.Grow(frameHeader + len(fields) + len(head) + 9)
	body.Write(make([]byte, frameHeader))
	body.WriteString(`{"type":`)
	body.Write(head)
	if len(fields) > 2 {
		body.WriteByte(',')
	}
	body.Write(fields[1:])
	frame := body.Bytes()
	n := len(frame) - frameHeader
	if n > MaxFrame {
		return fmt.Errorf("%w: %s frame of %d bytes is over %d", ErrProtocol, m.FrameType(), n, MaxFrame)
	}
	binary.BigEndian.PutUint32(frame, uint32(n)) //nolint:gosec // n <= MaxFrame
	if _, err := w.Write(frame); err != nil {
		return fmt.Errorf("write %s frame: %w", m.FrameType(), err)
	}
	return nil
}

// ReadFrame reads one frame and returns a pointer to its message, such as
// *Run. It returns io.EOF when r ends at a frame boundary; any other failure
// to read, a length over MaxFrame, a body that is not a JSON object, an
// unknown type or a member of the wrong JSON type matches ErrProtocol.
func ReadFrame(r io.Reader) (Message, error) {
	var head [frameHeader]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		return nil, fmt.Errorf("%w: read frame length: %w", ErrProtocol, err)
	}
	n := binary.BigEndian.Uint32(head[:])
	if n > MaxFrame {
		return nil, fmt.Errorf("%w: frame of %d bytes is over %d", ErrProtocol, n, MaxFrame)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		// A complete prefix commits the reader to a body. EOF here is a
		// truncated frame even when none of the promised bytes arrived.
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, fmt.Errorf("%w: read frame body: %w", ErrProtocol, err)
	}
	var typed struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(body, &typed); err != nil {
		return nil, fmt.Errorf("%w: decode frame: %w", ErrProtocol, err)
	}
	m := newMessage(typed.Type)
	if m == nil {
		return nil, fmt.Errorf("%w: unknown frame type %q", ErrProtocol, typed.Type)
	}
	if err := json.Unmarshal(body, m); err != nil {
		return nil, fmt.Errorf("%w: decode %s frame: %w", ErrProtocol, typed.Type, err)
	}
	return m, nil
}
