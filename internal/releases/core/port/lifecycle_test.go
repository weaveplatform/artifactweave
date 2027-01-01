package port

import (
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// A window needs a positive limit and an offset that is not negative; a
// query needs its required fields and an order its list has, and takes the
// default order when it names none.
func TestUnitLifecycleQueries(t *testing.T) {
	for w, ok := range map[Window]bool{
		{Limit: 1}:              true,
		{Offset: 5, Limit: 100}: true,
		{}:                      false,
		{Offset: 3}:             false,
		{Limit: -1}:             false,
		{Offset: -1, Limit: 1}:  false,
	} {
		if err := w.Check(); (err == nil) != ok || (!ok && !errors.Is(err, kernel.ErrInvalid)) {
			t.Errorf("Check(%+v) = %v, want allowed %t", w, err, ok)
		}
	}

	one := Window{Limit: 1}
	for _, orderBy := range []string{"", OrderCreated, OrderCreatedBy, OrderName, OrderVersion, OrderPromotionCreated} {
		q, err := VersionQuery{Repository: "release-bundles-v2", Name: "app", OrderBy: orderBy, Asc: true, Window: one}.Normalize()
		want := orderBy
		if want == "" {
			want = OrderCreated
		}
		if err != nil || q.OrderBy != want || q.Name != "app" || !q.Asc || q.Window != one {
			t.Errorf("VersionQuery order %q = %+v, %v", orderBy, q, err)
		}
	}
	for what, q := range map[string]VersionQuery{
		"no repository":     {Window: one},
		"an unknown order":  {Repository: "r", OrderBy: "size", Window: one},
		"a promotion order": {Repository: "r", OrderBy: OrderEnvironment, Window: one},
		"the deleted order": {Repository: "r", OrderBy: OrderDeleted, Window: one},
		"no window":         {Repository: "r"},
	} {
		if _, err := q.Normalize(); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("VersionQuery with %s = %v, want invalid", what, err)
		}
	}

	for _, orderBy := range []string{"", OrderCreated, OrderCreatedBy, OrderEnvironment, OrderVersion} {
		q, err := PromotionQuery{Repository: "r", Name: "app", Version: "1.0", OrderBy: orderBy, Window: one}.Normalize()
		want := orderBy
		if want == "" {
			want = OrderCreated
		}
		if err != nil || q.OrderBy != want || q.Version != "1.0" || q.Window != one {
			t.Errorf("PromotionQuery order %q = %+v, %v", orderBy, q, err)
		}
	}
	for what, q := range map[string]PromotionQuery{
		"no repository":    {Name: "app", Window: one},
		"no name":          {Repository: "r", Window: one},
		"an unknown order": {Repository: "r", Name: "app", OrderBy: "stage", Window: one},
		"a name order":     {Repository: "r", Name: "app", OrderBy: OrderName, Window: one},
		"no window":        {Repository: "r", Name: "app"},
	} {
		if _, err := q.Normalize(); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("PromotionQuery with %s = %v, want invalid", what, err)
		}
	}

	for orderBy, want := range map[string]string{
		"": OrderDeleted, OrderDeleted: OrderDeleted, OrderName: OrderName, OrderVersion: OrderVersion,
	} {
		if got, err := DeletedOrder(orderBy); err != nil || got != want {
			t.Errorf("DeletedOrder(%q) = %q, %v; want %q", orderBy, got, err, want)
		}
	}
	for _, orderBy := range []string{"size", OrderCreated, OrderEnvironment} {
		if _, err := DeletedOrder(orderBy); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("DeletedOrder(%q) = %v, want invalid", orderBy, err)
		}
	}
}
