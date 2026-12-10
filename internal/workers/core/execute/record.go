package execute

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// redactedValue replaces every secret value in a recorded log, result or
// error and in a server log line (decision 0017) [I].
const redactedValue = "***"

// redactor replaces a set of secret values, longest first, so that a value
// that contains another is replaced whole.
type redactor struct{ values []string }

func newRedactor(values []string) redactor {
	var out []string
	for _, v := range values {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return redactor{values: out}
}

// text redacts a plain string.
func (r redactor) text(s string) string {
	for _, v := range r.values {
		s = strings.ReplaceAll(s, v, redactedValue)
	}
	return s
}

// json masks decoded JSON keys and values. Preserve the original encoding of
// unaffected tokens (including large numbers) and quote a masked scalar.
func (r redactor) json(b []byte) []byte {
	if !json.Valid(b) {
		return nil
	}
	if len(r.values) == 0 {
		return b
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var masked bytes.Buffer
	var copied int64
	for {
		start := d.InputOffset()
		token, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil
		}
		if _, delim := token.(json.Delim); delim {
			continue
		}
		end := d.InputOffset()
		raw := bytes.TrimLeft(b[start:end], ",: \t\r\n")
		value, ok := token.(string)
		if !ok {
			value = string(raw)
		}
		after := r.text(value)
		if after == value {
			continue
		}
		masked.Write(b[copied : end-int64(len(raw))])
		encoded, _ := json.Marshal(after) // a string always marshals
		masked.Write(encoded)
		copied = end
	}
	if copied == 0 {
		return b
	}
	masked.Write(b[copied:])
	return masked.Bytes()
}

// logs redacts the console lines.
func (r redactor) logs(in []model.LogEntry) []model.LogEntry {
	out := make([]model.LogEntry, len(in))
	for i, l := range in {
		l.Level = r.text(l.Level)
		l.Message = r.text(l.Message)
		out[i] = l
	}
	return out
}

// encodeLogs is the Logs column: a JSON array of the entries, nil for
// none.
func encodeLogs(entries []model.LogEntry) []byte {
	if len(entries) == 0 {
		return nil
	}
	b, err := json.Marshal(entries)
	if err != nil {
		return nil
	}
	return b
}

// entrySize is what an entry counts against workers.history_max_entry_size:
// the payload, the result, the logs and the error message.
func entrySize(e model.WorkerExecution) int64 {
	return int64(len(e.Payload) + len(e.Result) + len(e.Logs) + len(e.Error))
}

// truncate cuts e to limit bytes, as 7.x's maxEntrySizeKb does: the newest
// console lines go first, then the result is cut to a JSON string holding
// the start of its text, then the payload goes. An error too large on its own
// is cut on a UTF-8 boundary. A cut entry is marked
// Truncated.
func truncate(e *model.WorkerExecution, logs []model.LogEntry, limit int64) {
	if entrySize(*e) <= limit {
		return
	}
	e.Truncated = true
	// The most lines that fit, found by halving rather than one line at a
	// time, since a chatty script can leave thousands.
	fits := func(n int) bool {
		c := *e
		c.Logs = encodeLogs(logs[:n])
		return entrySize(c) <= limit
	}
	keep := sort.Search(len(logs)+1, func(n int) bool { return !fits(n) }) - 1
	e.Logs = encodeLogs(logs[:max(keep, 0)])
	if entrySize(*e) <= limit {
		return
	}
	room := limit - int64(len(e.Payload)+len(e.Logs)+len(e.Error))
	e.Result = cutJSON(e.Result, room)
	if entrySize(*e) > limit {
		e.Payload = nil
	}
	if int64(len(e.Error)) > limit {
		end := limit
		for end > 0 && !utf8.RuneStart(e.Error[end]) {
			end--
		}
		e.Error = e.Error[:end]
	}
}

// cutJSON returns the start of text as a JSON string no longer than room
// bytes, nil when not even an empty string fits.
func cutJSON(text []byte, room int64) []byte {
	if len(text) == 0 || room < 2 {
		return nil
	}
	s := string(text)
	for {
		b, err := json.Marshal(s)
		if err == nil && int64(len(b)) <= room {
			return b
		}
		if s == "" {
			return nil
		}
		// Escapes make the encoding longer than the text, so cut by what
		// is over and at least one character, on a character boundary.
		cut := max(int64(len(b))-room, 1)
		end := max(int64(len(s))-cut, 0)
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		s = s[:end]
	}
}
