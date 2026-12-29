package port_test

import (
	"errors"
	"testing"
	"time"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func record(id, name, category, kind string, verified bool, at int64) evidenceapi.Evidence {
	e := evidenceapi.Evidence{
		ID: id, Name: name, PredicateCategory: category, PredicateType: kind, CreatedAt: time.UnixMicro(at),
	}
	if verified {
		e.Verdict = evidenceapi.Verdict{Signature: evidenceapi.SignatureValid, KeyFingerprint: "fp"}
	}
	return e
}

// TestUnitCursorsBelongToTheirOrder: a cursor decodes to the position of
// the record it was made for in the order it was made in, the zero order
// being created_at descending; in any other order, and when it is not a
// cursor of this list at all, it is refused; and a value that holds the
// byte separating a cursor's parts survives.
func TestUnitCursorsBelongToTheirOrder(t *testing.T) {
	e := record("id-1", "na\x1fme", "Audit", "https://t.invalid/\x1f", true, 1234567)
	for _, c := range []struct {
		order evidenceapi.Order
		want  port.Position
	}{
		{evidenceapi.Order{}, port.Position{Number: 1234567, ID: "id-1"}},
		{evidenceapi.Order{Field: evidenceapi.OrderCreatedAt, Ascending: true}, port.Position{Number: 1234567, ID: "id-1"}},
		{evidenceapi.Order{Field: evidenceapi.OrderVerified}, port.Position{Number: 1, ID: "id-1"}},
		{evidenceapi.Order{Field: evidenceapi.OrderName}, port.Position{Text: "na\x1fme", ID: "id-1"}},
		{evidenceapi.Order{Field: evidenceapi.OrderPredicateCategory, Ascending: true}, port.Position{Text: "Audit", ID: "id-1"}},
		{evidenceapi.Order{Field: evidenceapi.OrderPredicateType}, port.Position{Text: "https://t.invalid/\x1f", ID: "id-1"}},
	} {
		after := kernel.Page{After: port.Cursor(c.order, e)}
		got, ok, err := port.After(after, c.order)
		if err != nil || !ok || got != c.want {
			t.Errorf("order %+v: position %+v, %v, %v; want %+v", c.order, got, ok, err, c.want)
		}
		turned := c.order
		turned.Ascending = !turned.Ascending
		if _, _, err := port.After(after, turned); !errors.Is(err, kernel.ErrInvalidCursor) {
			t.Errorf("order %+v, cursor of the other direction: %v", c.order, err)
		}
	}
	if port.Cursor(evidenceapi.Order{}, e) != port.Cursor(evidenceapi.Order{Field: evidenceapi.OrderCreatedAt}, e) {
		t.Error("the zero order and created_at descending give different cursors")
	}
	if _, ok, err := port.After(kernel.Page{}, evidenceapi.Order{}); ok || err != nil {
		t.Errorf("the first page: %v, %v", ok, err)
	}
	if _, _, err := port.After(kernel.Page{}, evidenceapi.Order{Field: "id"}); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("an order by no field: %v", err)
	}
	for name, c := range map[string]struct {
		order evidenceapi.Order
		after string
	}{
		"two parts":             {evidenceapi.Order{}, kernel.Cursor("1", "a")},
		"a time that is text":   {evidenceapi.Order{}, kernel.Cursor("created_at-", "soon", "a")},
		"text that is not base": {evidenceapi.Order{Field: evidenceapi.OrderName}, kernel.Cursor("name-", "%", "a")},
		"not base64":            {evidenceapi.Order{}, "%"},
	} {
		if _, ok, err := port.After(kernel.Page{After: c.after}, c.order); ok || !errors.Is(err, kernel.ErrInvalidCursor) {
			t.Errorf("%s: %v, %v", name, ok, err)
		}
	}
}

// TestUnitCompareAndBeyondAgree: Compare orders by the field in its
// direction and then by id ascending, text byte by byte, and Beyond is
// true of exactly the records Compare puts after the one a position names.
func TestUnitCompareAndBeyondAgree(t *testing.T) {
	list := []evidenceapi.Evidence{
		record("a", "B", "x", "t2", false, 5),
		record("b", "a", "X", "t1", true, 5),
		record("c", "a", "", "t1", false, 9),
		record("d", "", "x", "", true, 1),
	}
	fields := []evidenceapi.OrderField{
		"", evidenceapi.OrderCreatedAt, evidenceapi.OrderName, evidenceapi.OrderPredicateCategory,
		evidenceapi.OrderPredicateType, evidenceapi.OrderVerified,
	}
	for _, f := range fields {
		for _, ascending := range []bool{false, true} {
			o := evidenceapi.Order{Field: f, Ascending: ascending}
			for _, x := range list {
				pos, _, err := port.After(kernel.Page{After: port.Cursor(o, x)}, o)
				if err != nil {
					t.Fatal(err)
				}
				for _, y := range list {
					c := port.Compare(o, x, y)
					if (c < 0) != pos.Beyond(o, y) || (c == 0) != (x.ID == y.ID) || c != -port.Compare(o, y, x) {
						t.Errorf("order %+v: Compare(%s, %s) = %d, Beyond %v", o, x.ID, y.ID, c, pos.Beyond(o, y))
					}
				}
			}
		}
	}
	// Upper case before lower, by bytes; the same value falls to the id.
	byName := evidenceapi.Order{Field: evidenceapi.OrderName, Ascending: true}
	if port.Compare(byName, list[0], list[1]) >= 0 || port.Compare(byName, list[1], list[2]) >= 0 {
		t.Error("names are not ordered byte by byte and then by id")
	}
	down := evidenceapi.Order{Field: evidenceapi.OrderName}
	if port.Compare(down, list[0], list[1]) <= 0 || port.Compare(down, list[1], list[2]) >= 0 {
		t.Error("a descending order did not turn the field alone")
	}
	if !port.Numeric(evidenceapi.Order{}) || !port.Numeric(evidenceapi.Order{Field: evidenceapi.OrderVerified}) ||
		port.Numeric(byName) || port.Field(evidenceapi.Order{}) != evidenceapi.OrderCreatedAt {
		t.Error("the numeric orders are created_at, which the zero order is, and verified")
	}
}

// TestUnitSubjectFolderAndFile: a path splits at its last slash, and a
// path without one is a file at the root.
func TestUnitSubjectFolderAndFile(t *testing.T) {
	for path, want := range map[string][2]string{
		"org/app/1.0/app.jar": {"org/app/1.0", "app.jar"},
		"org/app.jar":         {"org", "app.jar"},
		"app.jar":             {"", "app.jar"},
		"":                    {"", ""},
		"a b/c-d_e.tar.gz":    {"a b", "c-d_e.tar.gz"},
	} {
		if folder, file := port.SubjectFolder(path), port.SubjectFile(path); folder != want[0] || file != want[1] {
			t.Errorf("%q = %q, %q; want %q, %q", path, folder, file, want[0], want[1])
		}
	}
}
