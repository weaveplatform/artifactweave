package execute

import (
	"cmp"
	"encoding/json"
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

// json redacts a JSON document: each value as it appears inside a JSON
// string, escaped, and as it is, for one written outside a string.
func (r redactor) json(b []byte) []byte {
	if len(r.values) == 0 || len(b) == 0 {
		return b
	}
	s := string(b)
	for _, v := range r.values {
		if enc, err := json.Marshal(v); err == nil {
			s = strings.ReplaceAll(s, string(enc[1:len(enc)-1]), redactedValue)
		}
		s = strings.ReplaceAll(s, v, redactedValue)
	}
	return []byte(s)
}

// logs redacts the console lines.
func (r redactor) logs(in []model.LogEntry) []model.LogEntry {
	out := make([]model.LogEntry, len(in))
	for i, l := range in {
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
// the start of its text, and last the payload goes. A cut entry is marked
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
}

// cutJSON returns the start of text as a JSON string no longer than room
// bytes, nil when not even an empty string fits.
func cutJSON(text []byte, room int64) []byte {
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
