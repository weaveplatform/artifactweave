package remote_test

import (
	"bytes"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
)

func TestAccRemotePolicyKeyInitialization(t *testing.T) {
	st := inmem.New()
	const count = 8
	keys := make(chan []byte, count)
	errs := make(chan error, count)
	for range count {
		go func() { key, err := remote.PolicyKey(t.Context(), nil, st); keys <- key; errs <- err }()
	}
	var first []byte
	for range count {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
		key := <-keys
		if first == nil {
			first = key
		}
		if len(key) != 32 || !bytes.Equal(first, key) {
			t.Fatal("initialization disagreed")
		}
	}
	if err := st.Settings().
		Put(t.Context(), remote.PolicyKeySetting, []byte("short")); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.PolicyKey(t.Context(), nil, st); err == nil {
		t.Fatal("corrupt stored key accepted")
	}
}
