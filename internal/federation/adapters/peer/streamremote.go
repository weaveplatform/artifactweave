package peer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	corepeer "github.com/weaveplatform/artifactweave/internal/federation/core/peer"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	peergen "github.com/weaveplatform/artifactweave/internal/platform/gen/peer"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	peerclient "github.com/weaveplatform/artifactweave/pkg/client/peer"
)

// errAnswer reports a peer answer that is neither the operation's success
// nor one of the refusals the engine acts on.
var errAnswer = errors.New("unexpected peer answer")

// Only these verified stream refusals describe the stream's authorization.
// A transport or peer signature error reaches Push as a client error.
const (
	unknownStreamMessage = "This instance does not exchange the stream or the content with the caller"
	refusedStreamMessage = "This instance does not exchange the stream with the caller in this direction"
)

// StreamRemote is the delivery engine's transport (streamsync.Remote): the
// signed peer client calling another instance's stream and blob
// operations.
type StreamRemote struct{ Factory *Factory }

var _ streamsync.Remote = StreamRemote{}

// Push returns the verified receiver's position, including on a sequence conflict or divergence.
func (r StreamRemote) Push(ctx context.Context, peer model.Peer, b streamsync.Batch) (outbox.StreamPosition, error) {
	api, done, err := r.api(ctx, peer)
	if err != nil {
		return outbox.StreamPosition{}, err
	}
	defer done()
	body := peerclient.EventBatch{
		Origin: b.Origin, FromSeq: b.FromSeq, StreamId: b.StreamID,
		PreviousStreamId: optional(b.PreviousStreamID), PreviousId: optional(b.PreviousID),
		Events: make([]peerclient.Event, 0, len(b.Entries)),
	}
	if b.DivergenceNotice {
		body.DivergenceNotice = &b.DivergenceNotice
	}
	for _, en := range b.Entries {
		body.Events = append(body.Events, wireEvent(en))
	}
	resp, err := api.PushEventsWithResponse(ctx, b.Stream, &peerclient.PushEventsParams{}, body)
	if err != nil {
		return outbox.StreamPosition{}, fmt.Errorf("push %s to %s: %w", b.Stream, peer.InstanceID, err)
	}
	switch {
	case resp.StatusCode() == http.StatusOK && resp.JSON200 != nil:
		ack := resp.JSON200
		if ack.Origin != b.Origin || ack.Stream != b.Stream || ack.StreamId == nil || ack.AppliedId == nil {
			return outbox.StreamPosition{}, fmt.Errorf("%w: push %s to %s: invalid acknowledgement", errAnswer, b.Stream, peer.InstanceID)
		}
		return outbox.StreamPosition{StreamID: *ack.StreamId, Seq: ack.AppliedSeq, ID: *ack.AppliedId}, nil
	case resp.StatusCode() == http.StatusConflict:
		return outbox.StreamPosition{}, positionRefusal("push "+b.Stream, peer, resp.JSON409, resp.Body, true)
	case resp.StatusCode() == http.StatusNotFound && streamRefusal(resp.JSON404, resp.Body, http.StatusNotFound, unknownStreamMessage):
		return outbox.StreamPosition{}, fmt.Errorf("%w: %w", streamsync.ErrNoStream, answerError("push "+b.Stream, peer, resp.StatusCode(), resp.Body))
	case resp.StatusCode() == http.StatusForbidden && streamRefusal(resp.JSON403, resp.Body, http.StatusForbidden, refusedStreamMessage):
		return outbox.StreamPosition{}, fmt.Errorf("%w: %w", streamsync.ErrRefused, answerError("push "+b.Stream, peer, resp.StatusCode(), resp.Body))
	case resp.StatusCode() == http.StatusServiceUnavailable:
		// Resynchronising the stream from this instance, or briefly unable
		// to admit the batch: either way the dispatcher backs off.
		return outbox.StreamPosition{}, fmt.Errorf("%w: %w", streamsync.ErrBusy, answerError("push "+b.Stream, peer, resp.StatusCode(), resp.Body))
	default:
		return outbox.StreamPosition{}, answerError("push "+b.Stream, peer, resp.StatusCode(), resp.Body)
	}
}

func positionRefusal(operation string, peer model.Peer, body *peerclient.ErrorResponse, raw []byte, allowConflict bool) error {
	if body != nil && body.ExpectedSeq != nil && *body.ExpectedSeq > 0 && body.StreamId != nil && body.AppliedId != nil {
		at := outbox.StreamPosition{StreamID: *body.StreamId, Seq: *body.ExpectedSeq - 1, ID: *body.AppliedId}
		switch {
		case body.Code == "DIVERGED":
			return &streamsync.DivergedError{At: at}
		case allowConflict && body.Code == "CONFLICT":
			return &streamsync.ConflictError{Expected: *body.ExpectedSeq, At: at}
		}
	}
	return answerError(operation, peer, http.StatusConflict, raw)
}

func streamRefusal(flat *peerclient.ErrorResponse, body []byte, status int, message string) bool {
	if flat != nil && flat.Message == message {
		return true
	}
	var wrapped struct {
		Errors []struct {
			Status  int    `json:"status"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	return json.Unmarshal(body, &wrapped) == nil && len(wrapped.Errors) == 1 &&
		wrapped.Errors[0].Message == message && wrapped.Errors[0].Status == status
}

// Pull reads a page of the peer's entries; a 410 is streamsync.ErrGone.
func (r StreamRemote) Pull(ctx context.Context, peer model.Peer, stream string, at outbox.StreamPosition, limit int) (streamsync.Page, error) {
	api, done, err := r.api(ctx, peer)
	if err != nil {
		return streamsync.Page{}, err
	}
	defer done()
	params := &peerclient.PullEventsParams{
		After: &at.Seq, StreamId: optional(at.StreamID), AfterId: optional(at.ID),
		Receipt: optional(at.Receipt), Limit: &limit,
	}
	resp, err := api.PullEventsWithResponse(ctx, stream, params)
	if err != nil {
		return streamsync.Page{}, fmt.Errorf("pull %s from %s: %w", stream, peer.InstanceID, err)
	}
	switch {
	case resp.StatusCode() == http.StatusOK && resp.JSON200 != nil:
	case resp.StatusCode() == http.StatusConflict:
		return streamsync.Page{}, positionRefusal("pull "+stream, peer, resp.JSON409, resp.Body, false)
	case resp.StatusCode() == http.StatusGone:
		return streamsync.Page{}, streamsync.ErrGone
	default:
		return streamsync.Page{}, answerError("pull "+stream, peer, resp.StatusCode(), resp.Body)
	}
	page := streamsync.Page{
		Origin: resp.JSON200.Origin, StreamID: resp.JSON200.StreamId,
		PreviousStreamID: deref(resp.JSON200.PreviousStreamId), PreviousID: deref(resp.JSON200.PreviousId),
	}
	if page.StreamID == "" || resp.JSON200.Stream != stream {
		return streamsync.Page{}, fmt.Errorf("%w: pull %s from %s: invalid stream identity", errAnswer, stream, peer.InstanceID)
	}
	if resp.JSON200.Origin != peer.InstanceID {
		return streamsync.Page{}, fmt.Errorf("%w: pull %s from %s: the page names origin %s",
			errAnswer, stream, peer.InstanceID, resp.JSON200.Origin)
	}
	for _, ev := range resp.JSON200.Events {
		if !validEntryID(ev.Id) {
			return streamsync.Page{}, fmt.Errorf("%w: pull %s from %s: event %d has an invalid id", errAnswer, stream, peer.InstanceID, ev.Seq)
		}
		en, ok := entryOfClient(ev)
		if !ok {
			return streamsync.Page{}, fmt.Errorf("%w: pull %s from %s: event %d has hlc %q",
				errAnswer, stream, peer.InstanceID, ev.Seq, ev.Hlc)
		}
		en.Origin, en.Stream = peer.InstanceID, stream
		page.Entries = append(page.Entries, en)
	}
	if resp.JSON200.NextAfter != nil {
		page.NextAfter = *resp.JSON200.NextAfter
	}
	return page, nil
}

// Snapshot reads a page of the peer's snapshot of stream; a 410 is
// streamsync.ErrGone.
func (r StreamRemote) Snapshot(
	ctx context.Context, peer model.Peer, stream, cursor string, at outbox.StreamPosition, limit int,
) (streamsync.SnapshotPage, error) {
	api, done, err := r.api(ctx, peer)
	if err != nil {
		return streamsync.SnapshotPage{}, err
	}
	defer done()
	params := &peerclient.GetSnapshotParams{Limit: &limit}
	if cursor != "" {
		params.Cursor = &cursor
	} else {
		params.After, params.StreamId, params.AfterId = &at.Seq, optional(at.StreamID), optional(at.ID)
	}
	resp, err := api.GetSnapshotWithResponse(ctx, stream, params)
	if err != nil {
		return streamsync.SnapshotPage{}, fmt.Errorf("snapshot %s from %s: %w", stream, peer.InstanceID, err)
	}
	switch {
	case resp.StatusCode() == http.StatusOK && resp.JSON200 != nil:
	case resp.StatusCode() == http.StatusConflict:
		return streamsync.SnapshotPage{}, positionRefusal("snapshot "+stream, peer, resp.JSON409, resp.Body, false)
	case resp.StatusCode() == http.StatusGone:
		return streamsync.SnapshotPage{}, streamsync.ErrGone
	default:
		return streamsync.SnapshotPage{}, answerError("snapshot "+stream, peer, resp.StatusCode(), resp.Body)
	}
	if resp.JSON200.Origin != peer.InstanceID || resp.JSON200.Stream != stream {
		return streamsync.SnapshotPage{}, fmt.Errorf("%w: snapshot %s from %s: the page names origin %s and stream %s",
			errAnswer, stream, peer.InstanceID, resp.JSON200.Origin, resp.JSON200.Stream)
	}
	if resp.JSON200.StreamId == "" || resp.JSON200.SequenceId == nil {
		return streamsync.SnapshotPage{}, fmt.Errorf("%w: snapshot %s from %s: missing checkpoint identity", errAnswer, stream, peer.InstanceID)
	}
	if (resp.JSON200.ResetForced != nil) != (deref(resp.JSON200.Receipt) != "") {
		return streamsync.SnapshotPage{}, fmt.Errorf("%w: snapshot %s from %s: reset mode and receipt must occur together", errAnswer, stream, peer.InstanceID)
	}
	page := streamsync.SnapshotPage{
		Origin: peer.InstanceID, Stream: stream, Sequence: resp.JSON200.Sequence,
		StreamID: resp.JSON200.StreamId, SequenceID: *resp.JSON200.SequenceId, Receipt: deref(resp.JSON200.Receipt),
		ResetForced: resp.JSON200.ResetForced != nil && *resp.JSON200.ResetForced,
	}
	for _, w := range resp.JSON200.Entries {
		en, ok := snapshotEntryFrom(peergenSnapshotEntry(w))
		if !ok {
			return streamsync.SnapshotPage{}, fmt.Errorf("%w: snapshot %s from %s: entry %q has hlc %q",
				errAnswer, stream, peer.InstanceID, w.Key, w.Hlc)
		}
		page.Entries = append(page.Entries, en)
	}
	if resp.JSON200.NextCursor != nil {
		page.NextCursor = *resp.JSON200.NextCursor
	}
	if resp.JSON200.FirstCursor != nil {
		page.FirstCursor = *resp.JSON200.FirstCursor
	}
	return page, nil
}

func peergenSnapshotEntry(w peerclient.SnapshotEntry) peergen.SnapshotEntry {
	out := peergen.SnapshotEntry{
		Key: w.Key, Hlc: w.Hlc, Origin: w.Origin, Deleted: w.Deleted, Payload: w.Payload, KeepEvidence: w.KeepEvidence,
	}
	if w.Blob != nil {
		out.Blob = &peergen.BlobReference{Sha256: w.Blob.Sha256, Size: w.Blob.Size}
	}
	return out
}

// FetchBlob streams the peer's blob to into. The answer's signature covers
// its Content-Digest, which must be the SHA-256 asked for; the content is
// hashed as into reads it, and content that does not match is an error
// even when into accepted it, so into must not make it visible before it
// returns (the blob store's commit checks the SHA-256 itself).
func (r StreamRemote) FetchBlob(ctx context.Context, peer model.Peer, sum string, into func(io.Reader) error) error {
	c, err := r.Factory.Client(ctx, peer)
	if err != nil {
		return fmt.Errorf("peer %s: %w", peer.InstanceID, err)
	}
	defer c.Close()
	// The trailing slash keeps the prefix when the operation's path is
	// resolved against it, as the generated client's constructor adds.
	req, err := peerclient.NewGetBlobRequest(c.base.String()+Prefix+"/", sum, &peerclient.GetBlobParams{})
	if err != nil {
		return fmt.Errorf("blob %s request: %w", sum, err)
	}
	req = req.WithContext(ctx)
	return c.Stream(req, func(resp *http.Response) error {
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
			return answerError("fetch blob "+sum, peer, resp.StatusCode, body)
		}
		want, err := corepeer.DigestSHA256(resp.Header.Get(corepeer.HeaderContentDigest))
		if err != nil {
			return fmt.Errorf("fetch blob %s from %s: %w", sum, peer.InstanceID, err)
		}
		if hex.EncodeToString(want) != sum {
			return fmt.Errorf("fetch blob %s from %s: %w: the answer carries other content",
				sum, peer.InstanceID, corepeer.ErrDigest)
		}
		h := sha256.New()
		if err := into(io.TeeReader(resp.Body, h)); err != nil {
			return err
		}
		return checkSum(h, want, sum, peer)
	})
}

func checkSum(h hash.Hash, want []byte, sum string, peer model.Peer) error {
	if !bytes.Equal(h.Sum(nil), want) {
		return fmt.Errorf("fetch blob %s from %s: %w", sum, peer.InstanceID, corepeer.ErrDigest)
	}
	return nil
}

func (r StreamRemote) api(ctx context.Context, peer model.Peer) (*peerclient.ClientWithResponses, func(), error) {
	c, err := r.Factory.Client(ctx, peer)
	if err != nil {
		return nil, nil, fmt.Errorf("peer %s: %w", peer.InstanceID, err)
	}
	api, err := c.API()
	if err != nil {
		c.Close()
		return nil, nil, fmt.Errorf("peer %s: %w", peer.InstanceID, err)
	}
	return api, c.Close, nil
}

// answerError names an answer the engine does not act on, with the start
// of its body, which on the flat envelope says why.
func answerError(what string, peer model.Peer, status int, body []byte) error {
	const shown = 512
	if len(body) > shown {
		body = body[:shown]
	}
	return fmt.Errorf("%w: %s at %s: %d %s", errAnswer, what, peer.InstanceID, status, bytes.TrimSpace(body))
}

// wireEvent writes an outbox entry as the client's wire event.
func wireEvent(en outbox.OutboxEntry) peerclient.Event {
	ev := eventOf(en)
	out := peerclient.Event{Id: ev.Id, Seq: ev.Seq, Hlc: ev.Hlc, Type: ev.Type, Payload: ev.Payload}
	if ev.Blob != nil {
		out.Blob = &peerclient.BlobReference{Sha256: ev.Blob.Sha256, Size: ev.Blob.Size}
	}
	return out
}

// entryOfClient reads the client's wire event into an outbox entry.
func entryOfClient(ev peerclient.Event) (outbox.OutboxEntry, bool) {
	return entryOf(peergenEvent(ev))
}

func peergenEvent(ev peerclient.Event) peergen.Event {
	out := peergen.Event{Id: ev.Id, Seq: ev.Seq, Hlc: ev.Hlc, Type: ev.Type, Payload: ev.Payload}
	if ev.Blob != nil {
		out.Blob = &peergen.BlobReference{Sha256: ev.Blob.Sha256, Size: ev.Blob.Size}
	}
	return out
}
