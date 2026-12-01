package mirror

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/session"
)

// ErrNoUpload reports a member session call made outside a mirror upload:
// the member's store was given MemberSessions but used on its own.
var ErrNoUpload = errors.New("blob/mirror: member session used outside a mirror upload")

// MemberSessions is the session store to build a mirror member's s3, gcs or
// azure store with (decision 0028, "Member sessions"). The sessions it keeps
// belong to the mirror upload that calls the member: they live in that
// upload's memory while it runs, and the mirror saves them in its own session
// record wherever it saves that, so an upload still resumes in a later
// request or another process.
//
// A member session therefore never touches the metadata store by itself. A
// member still committing after the quorum (a straggler) outlives the
// caller's metadata transaction, and with the uploads table behind its
// session it would read and write through a transaction that has since
// committed (issue 2069). Writing those sessions on the pool instead cannot
// work either: on PostgreSQL the pool does not see rows the caller's
// transaction wrote, and on SQLite it would wait for the writer that the
// caller holds while it waits for the quorum.
func MemberSessions() session.Store { return memberSessions{} }

type memberSessions struct{}

func (memberSessions) Put(ctx context.Context, id string, state []byte, _ int64) error {
	h, err := heldIn(ctx)
	if err != nil {
		return err
	}
	h.put(id, state)
	return nil
}

func (memberSessions) Get(ctx context.Context, id string) ([]byte, error) {
	h, err := heldIn(ctx)
	if err != nil {
		return nil, err
	}
	return h.get(id)
}

func (memberSessions) Delete(ctx context.Context, id string) error {
	h, err := heldIn(ctx)
	if err != nil {
		return err
	}
	h.remove(id)
	return nil
}

// held is the member sessions of one mirror upload, keyed by session ID.
// Members append and commit in parallel, so it is locked.
type held struct {
	mu sync.Mutex
	m  map[string]json.RawMessage
}

func newHeld() *held { return &held{m: map[string]json.RawMessage{}} }

func (h *held) put(id string, state []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.m[id] = slices.Clone(state)
}

func (h *held) get(id string) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st, ok := h.m[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", blob.ErrUploadUnknown, id)
	}
	return slices.Clone(st), nil
}

func (h *held) remove(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.m, id)
}

// state is the saved session id, or nil when the member has none.
func (h *held) state(id string) json.RawMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.m[id]
}

type heldKey struct{}

// with binds h to ctx for the member calls made with it.
func (h *held) with(ctx context.Context) context.Context {
	return context.WithValue(ctx, heldKey{}, h)
}

func heldIn(ctx context.Context) (*held, error) {
	h, ok := ctx.Value(heldKey{}).(*held)
	if !ok {
		return nil, ErrNoUpload
	}
	return h, nil
}
