package instance_test

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// instanceOf is the Store that EnsureInstance takes, over a fake identity
// store.
type instanceOf struct {
	inst instance.InstanceStore
}

func (s instanceOf) Instance() instance.InstanceStore { return s.inst }

type fakeInstance struct {
	instance.InstanceStore
	getErr, initErr error
}

func (f fakeInstance) Init(context.Context, instance.InstanceIdentity) error { return f.initErr }

func (f fakeInstance) Get(context.Context) (instance.InstanceIdentity, error) {
	return instance.InstanceIdentity{}, f.getErr
}

func (f fakeInstance) ID(context.Context) (string, error) { return "", f.getErr }

func (f fakeInstance) Update(context.Context, instance.InstanceIdentity) error { return nil }

func TestAccEnsureInstance(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	for name, tc := range map[string]struct {
		inst fakeInstance
		ok   bool
	}{
		"read fails":  {fakeInstance{getErr: boom}, false},
		"init fails":  {fakeInstance{getErr: kernel.ErrNotFound, initErr: boom}, false},
		"lost a race": {fakeInstance{getErr: kernel.ErrNotFound, initErr: kernel.ErrConflict}, true},
	} {
		err := instance.EnsureInstance(ctx, instanceOf{tc.inst})
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A producer must receive the original storage failure instead of appending
// with an empty or freshly generated origin after initialization failed.
func TestUnitEnsureIDPreservesInitializationFailure(t *testing.T) {
	boom := errors.New("identity storage unavailable")
	st := instanceOf{idBeforeInitFailure{fakeInstance: fakeInstance{getErr: kernel.ErrNotFound, initErr: boom}}}
	if id, err := instance.EnsureID(t.Context(), st); id != "" || !errors.Is(err, boom) {
		t.Fatalf("failed initialization returned origin %q, %v", id, err)
	}
}

type idBeforeInitFailure struct{ fakeInstance }

func (idBeforeInitFailure) ID(context.Context) (string, error) { return "", kernel.ErrNotFound }

type failingNamespace struct {
	instance.InstanceStore
	readErrs []error
	writeErr error
	reads    int
	writes   int
}

func (f *failingNamespace) NamespaceID(context.Context) (string, error) {
	err := f.readErrs[f.reads]
	f.reads++
	return "", err
}

func (f *failingNamespace) SetNamespaceIfEmpty(context.Context, string) error {
	f.writes++
	return f.writeErr
}

func TestUnitEnsureNamespacePreservesStorageFailure(t *testing.T) {
	boom := errors.New("namespace storage unavailable")
	for _, tc := range []struct {
		name   string
		reads  []error
		write  error
		writes int
	}{
		{name: "initial lookup", reads: []error{boom}},
		{name: "backfill write", reads: []error{nil}, write: boom, writes: 1},
		{name: "winner lookup", reads: []error{nil, boom}, writes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &failingNamespace{readErrs: tc.reads, writeErr: tc.write}
			id, err := instance.EnsureNamespace(t.Context(), store)
			if id != "" || !errors.Is(err, boom) {
				t.Fatalf("EnsureNamespace returned %q, %v, want empty namespace and storage failure", id, err)
			}
			if store.reads != len(tc.reads) || store.writes != tc.writes {
				t.Fatalf("namespace store calls: %d reads, %d writes", store.reads, store.writes)
			}
		})
	}
}
