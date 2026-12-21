package httpsso

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// publisher records every assertion and answers err, or a principal named
// after the assertion.
type publisher struct {
	calls []accessapi.ExternalAssertion
	err   error
}

func (p *publisher) Publish(_ context.Context, a accessapi.ExternalAssertion) (kernel.Principal, error) {
	p.calls = append(p.calls, a)
	if p.err != nil {
		return kernel.Principal{}, p.err
	}
	return kernel.Principal{Name: a.Username, Password: true}, nil
}

func (p *publisher) Enabled(context.Context) (bool, error) { return true, nil }

var errStore = errors.New("store unreachable")

func TestUnitHTTPSSOAsserted(t *testing.T) {
	ctx := t.Context()
	asserted := func(a assertion) context.Context { return withAssertion(ctx, a) }
	alice := assertion{User: "alice", Revision: "r1", SyncGroups: true}

	t.Run("no_assertion", func(t *testing.T) {
		pub := &publisher{}
		_, ok, err := (&Trust{Publisher: pub}).Asserted(ctx)
		if ok || err != nil || len(pub.calls) != 0 {
			t.Fatalf("asserted %v, %v, %d publications", ok, err, len(pub.calls))
		}
	})
	t.Run("invalid", func(t *testing.T) {
		pub := &publisher{}
		_, ok, err := (&Trust{Publisher: pub}).Asserted(asserted(assertion{Invalid: true}))
		if !ok || !errors.Is(err, kernel.ErrBadCredentials) || len(pub.calls) != 0 {
			t.Fatalf("asserted %v, %v, %d publications", ok, err, len(pub.calls))
		}
	})
	t.Run("no_publisher", func(t *testing.T) {
		if _, ok, err := (&Trust{}).Asserted(asserted(alice)); !ok || !errors.Is(err, kernel.ErrBadCredentials) {
			t.Fatalf("asserted %v, %v", ok, err)
		}
	})
	t.Run("hit_miss_expiry", func(t *testing.T) {
		now := time.Unix(100, 0)
		pub := &publisher{}
		tr := &Trust{Publisher: pub, Now: func() time.Time { return now }, Groups: func(_ context.Context, name string) ([]string, bool, error) {
			return []string{name + "-group"}, true, nil
		}}
		p, ok, err := tr.Asserted(asserted(alice))
		if !ok || err != nil || p.Name != "alice" {
			t.Fatalf("miss: %+v %v %v", p, ok, err)
		}
		want := accessapi.ExternalAssertion{
			Provider: accessapi.ExternalProvider{Kind: "httpsso", Name: "default"}, Username: "alice",
			Groups: []string{"alice-group"}, GroupsRead: true, Revision: "r1",
		}
		if got := pub.calls[0]; got.Provider != want.Provider || got.Username != want.Username ||
			!slices.Equal(got.Groups, want.Groups) || !got.GroupsRead || got.Revision != want.Revision {
			t.Fatalf("published %+v, want %+v", got, want)
		}
		if _, _, err := tr.Asserted(asserted(alice)); err != nil || len(pub.calls) != 1 {
			t.Fatalf("hit published again: %d, %v", len(pub.calls), err)
		}
		// Another revision is another key.
		if _, _, err := tr.Asserted(asserted(assertion{User: "alice", Revision: "r2"})); err != nil || len(pub.calls) != 2 {
			t.Fatalf("another revision answered from the cache: %d, %v", len(pub.calls), err)
		}
		now = now.Add(DefaultLoginTTL)
		if _, _, err := tr.Asserted(asserted(alice)); err != nil || len(pub.calls) != 3 {
			t.Fatalf("expired entry answered: %d, %v", len(pub.calls), err)
		}
		tr.Invalidate()
		if _, _, err := tr.Asserted(asserted(alice)); err != nil || len(pub.calls) != 4 {
			t.Fatalf("Invalidate kept the entry: %d, %v", len(pub.calls), err)
		}
	})
	t.Run("group_read_failure", func(t *testing.T) {
		for name, groups := range map[string]func(context.Context, string) ([]string, bool, error){
			"error":     func(context.Context, string) ([]string, bool, error) { return nil, false, errStore },
			"not_found": func(context.Context, string) ([]string, bool, error) { return nil, false, nil },
		} {
			pub := &publisher{}
			if _, _, err := (&Trust{Publisher: pub, Groups: groups}).Asserted(asserted(alice)); err != nil {
				t.Fatal(name, err)
			}
			if pub.calls[0].GroupsRead {
				t.Fatalf("%s: published GroupsRead true", name)
			}
		}
		pub := &publisher{}
		read := false
		tr := &Trust{Publisher: pub, Groups: func(context.Context, string) ([]string, bool, error) { read = true; return nil, true, nil }}
		if _, _, err := tr.Asserted(asserted(assertion{User: "alice", Revision: "r1"})); err != nil || read {
			t.Fatalf("groups read with sync_ldap_groups off: %v %v", read, err)
		}
	})
	t.Run("refusal_not_cached", func(t *testing.T) {
		for _, refusal := range []error{kernel.ErrBadCredentials, kernel.ErrAccountLocked, fmt.Errorf("wrapped: %w", kernel.ErrBadCredentials)} {
			pub := &publisher{err: refusal}
			tr := &Trust{Publisher: pub}
			for range 2 {
				if _, ok, err := tr.Asserted(asserted(alice)); !ok || err != kernel.ErrBadCredentials { //nolint:errorlint // exactly the sentinel
					t.Fatalf("%v: %v %v", refusal, ok, err)
				}
			}
			if len(pub.calls) != 2 {
				t.Fatalf("%v: a refusal was remembered", refusal)
			}
		}
		pub := &publisher{err: errStore}
		if _, ok, err := (&Trust{Publisher: pub}).Asserted(asserted(alice)); !ok || !errors.Is(err, errStore) {
			t.Fatalf("store failure: %v %v", ok, err)
		}
	})
	t.Run("invalidated_publication_not_cached", func(t *testing.T) {
		var tr *Trust
		pub := &invalidating{publisher: &publisher{}, tr: &tr}
		tr = &Trust{Publisher: pub}
		for range 2 {
			if _, _, err := tr.Asserted(asserted(alice)); err != nil {
				t.Fatal(err)
			}
		}
		if len(pub.calls) != 2 {
			t.Fatal("a publication overtaken by Invalidate was remembered")
		}
	})
	t.Run("bounded", func(t *testing.T) {
		pub := &publisher{}
		tr := &Trust{Publisher: pub}
		for i := range maxLogins + 10 {
			if _, _, err := tr.Asserted(asserted(assertion{User: fmt.Sprint("u", i), Revision: "r"})); err != nil {
				t.Fatal(err)
			}
		}
		if len(tr.logins) > maxLogins {
			t.Fatalf("%d remembered, bound %d", len(tr.logins), maxLogins)
		}
	})
}

// invalidating invalidates its Trust while it publishes, as a settings
// write that commits during a publication does.
type invalidating struct {
	*publisher
	tr **Trust
}

func (i *invalidating) Publish(ctx context.Context, a accessapi.ExternalAssertion) (kernel.Principal, error) {
	(*i.tr).Invalidate()
	return i.publisher.Publish(ctx, a)
}
