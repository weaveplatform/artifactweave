package peers

import (
	"errors"
	"net/http"
	"testing"
)

// Only admission's refusal is sent again, and only admissionAttempts times:
// any other answer, another 503 included, reaches the caller at once.
func TestUnitRetryAdmission(t *testing.T) {
	type answer struct {
		status int
		body   string
		err    error
	}
	refused := answer{
		status: http.StatusServiceUnavailable,
		body:   `{"errors":[{"message":"API admission is temporarily unavailable","status":503}]}`,
	}
	ok := answer{status: http.StatusOK, body: "done"}
	otherUnavailable := answer{status: http.StatusServiceUnavailable, body: "maintenance"}
	failed := answer{err: errors.New("connection refused")}
	for _, tc := range []struct {
		name    string
		answers []answer
		want    answer
		sent    int
	}{
		{"admitted at once", []answer{ok}, ok, 1},
		{"admitted after a refusal", []answer{refused, ok}, ok, 2},
		{"refused every time", []answer{refused, refused, refused, ok}, refused, admissionAttempts},
		{"another 503", []answer{otherUnavailable, ok}, otherUnavailable, 1},
		{"a transport error", []answer{failed, ok}, failed, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent, logged := 0, 0
			status, body, err := retryAdmission(func(string, ...any) { logged++ }, 0, func() (int, string, error) {
				a := tc.answers[sent]
				sent++
				return a.status, a.body, a.err
			})
			if status != tc.want.status || body != tc.want.body || !errors.Is(err, tc.want.err) {
				t.Errorf("answer %d %q %v, want %+v", status, body, err, tc.want)
			}
			if sent != tc.sent || logged != tc.sent-1 {
				t.Errorf("sent %d times and logged %d, want %d and %d", sent, logged, tc.sent, tc.sent-1)
			}
		})
	}
}
