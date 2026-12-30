package peer

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	corepeer "github.com/weaveplatform/artifactweave/internal/federation/core/peer"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	peergen "github.com/weaveplatform/artifactweave/internal/platform/gen/peer"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// StreamService is the delivery engine the peer API's stream and blob
// operations call (streamsync.Engine).
type StreamService interface {
	Receive(ctx context.Context, caller model.Peer, b streamsync.Batch) (outbox.StreamPosition, error)
	Events(ctx context.Context, caller model.Peer, stream string, at outbox.StreamPosition, limit int) (streamsync.Page, error)
	Snapshot(ctx context.Context, caller model.Peer, stream, cursor string, at outbox.StreamPosition, limit int) (streamsync.SnapshotPage, error)
	Blob(ctx context.Context, caller model.Peer, sha256 string) (io.ReadSeekCloser, blob.Info, error)
	FullSync(ctx context.Context, peerID, stream string, forced bool) (model.FullSyncRun, error)
}

// StreamServer serves POST and GET /streams/{stream}/events, GET
// /streams/{stream}/snapshot and GET /blobs/{sha256} (decision 0021, "Wire
// contract") for the caller Server.Middleware verified.
type StreamServer struct {
	Streams StreamService
}

// PushEvents applies a pushed batch.
func (s StreamServer) PushEvents(
	ctx context.Context,
	req peergen.PushEventsRequestObject,
) (peergen.PushEventsResponseObject, error) {
	caller, ok := corepeer.Caller(ctx)
	if !ok {
		return nil, apierror.New(http.StatusUnauthorized, notSigned)
	}
	if req.Body == nil {
		return nil, apierror.New(http.StatusBadRequest, "The body is required")
	}
	if req.Body.Origin == "" || req.Body.FromSeq < 1 || req.Body.StreamId == "" || req.Body.Events == nil {
		return nil, apierror.New(http.StatusBadRequest, "origin, a positive from_seq, stream_id and events are required")
	}
	b := streamsync.Batch{
		Origin: req.Body.Origin, Stream: req.Stream, FromSeq: req.Body.FromSeq,
		StreamID: req.Body.StreamId, PreviousStreamID: deref(req.Body.PreviousStreamId), PreviousID: deref(req.Body.PreviousId),
		DivergenceNotice: req.Body.DivergenceNotice != nil && *req.Body.DivergenceNotice,
	}
	if b.DivergenceNotice && len(req.Body.Events) != 0 {
		return nil, apierror.New(http.StatusBadRequest, "A divergence notice must contain no events")
	}
	for _, ev := range req.Body.Events {
		if ev.Seq < 1 || ev.Type == "" {
			return nil, apierror.New(http.StatusBadRequest, "An event requires a positive seq and a type")
		}
		if !validEntryID(ev.Id) {
			return nil, apierror.New(http.StatusBadRequest, "An event id must be 32 lowercase hexadecimal digits")
		}
		en, ok := entryOf(ev)
		if !ok {
			return nil, apierror.New(http.StatusBadRequest,
				"Event "+strconv.FormatInt(ev.Seq, 10)+": hlc must be 16 and 8 lowercase hex digits around a dot")
		}
		b.Entries = append(b.Entries, en)
	}
	applied, err := s.Streams.Receive(ctx, caller, b)
	var conflict *streamsync.ConflictError
	if errors.Is(err, streamsync.ErrBusy) {
		// The caller's dispatcher backs off and pushes again; the full
		// sync takes about as long as its snapshot has pages.
		return peergen.PushEvents503JSONResponse{ServiceUnavailableJSONResponse: peergen.ServiceUnavailableJSONResponse{
			Body: peergen.ErrorResponse{
				Code:    "SERVICE_UNAVAILABLE",
				Message: "This instance is resynchronising the stream from the caller; push again later",
			},
			Headers: peergen.ServiceUnavailableResponseHeaders{RetryAfter: busyRetryAfter},
		}}, nil
	}
	if errors.As(err, &conflict) {
		message := "The batch must start at sequence " + strconv.FormatInt(conflict.Expected, 10)
		return peergen.PushEvents409JSONResponse(positionError("CONFLICT", message, conflict.Expected, conflict.At)), nil
	}
	if refusal, ok := divergedResponse(err); ok {
		return peergen.PushEvents409JSONResponse(refusal), nil
	}
	if err != nil {
		return nil, streamError(err)
	}
	return peergen.PushEvents200JSONResponse{
		Origin: b.Origin, Stream: b.Stream,
		AppliedSeq: applied.Seq, StreamId: &applied.StreamID, AppliedId: &applied.ID,
	}, nil
}

// PullEvents serves a peer that pulls.
func (s StreamServer) PullEvents(
	ctx context.Context,
	req peergen.PullEventsRequestObject,
) (peergen.PullEventsResponseObject, error) {
	caller, ok := corepeer.Caller(ctx)
	if !ok {
		return nil, apierror.New(http.StatusUnauthorized, notSigned)
	}
	at, err := queryPosition(req.Params.StreamId, req.Params.After, req.Params.AfterId)
	if err != nil {
		return nil, err
	}
	at.Receipt = deref(req.Params.Receipt)
	limit := streamsync.DefaultBatch
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	page, err := s.Streams.Events(ctx, caller, req.Stream, at, limit)
	if refusal, ok := divergedResponse(err); ok {
		return peergen.PullEvents409JSONResponse(refusal), nil
	}
	if err != nil {
		return nil, streamError(err)
	}
	events := make([]peergen.Event, 0, len(page.Entries))
	for _, en := range page.Entries {
		events = append(events, eventOf(en))
	}
	out := peergen.PullEvents200JSONResponse{
		Origin: page.Origin, Stream: req.Stream, Events: events, StreamId: page.StreamID,
		PreviousStreamId: optional(page.PreviousStreamID), PreviousId: optional(page.PreviousID),
	}
	if page.NextAfter > 0 {
		out.NextAfter = &page.NextAfter
	}
	return out, nil
}

func queryPosition(streamID *string, after *int64, id *string) (outbox.StreamPosition, error) {
	at := outbox.StreamPosition{StreamID: deref(streamID), ID: deref(id)}
	if after != nil {
		at.Seq = *after
	}
	if at.Seq > 0 && (at.StreamID == "" || at.ID == "") {
		return outbox.StreamPosition{}, apierror.New(http.StatusBadRequest, "A positive after requires stream_id and after_id")
	}
	return at, nil
}

func positionError(code, message string, expected int64, at outbox.StreamPosition) peergen.ErrorResponse {
	return peergen.ErrorResponse{
		Code: code, Message: message, ExpectedSeq: &expected,
		StreamId: &at.StreamID, AppliedId: &at.ID,
	}
}

func divergedResponse(err error) (peergen.ErrorResponse, bool) {
	var d *streamsync.DivergedError
	if !errors.As(err, &d) {
		return peergen.ErrorResponse{}, false
	}
	return positionError("DIVERGED", d.Error(), d.At.Seq+1, d.At), true
}

// busyRetryAfter is the Retry-After, in seconds, of a push refused while a
// full sync of its stream runs: the sweep that pushes again runs every 30.
const busyRetryAfter = 30

// GetSnapshot serves a page of a snapshot of the stream.
func (s StreamServer) GetSnapshot(
	ctx context.Context,
	req peergen.GetSnapshotRequestObject,
) (peergen.GetSnapshotResponseObject, error) {
	caller, ok := corepeer.Caller(ctx)
	if !ok {
		return nil, apierror.New(http.StatusUnauthorized, notSigned)
	}
	cursor := ""
	if req.Params.Cursor != nil {
		cursor = *req.Params.Cursor
	}
	limit := streamsync.DefaultBatch
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	var at outbox.StreamPosition
	if cursor == "" {
		var err error
		at, err = queryPosition(req.Params.StreamId, req.Params.After, req.Params.AfterId)
		if err != nil {
			return nil, err
		}
	}
	page, err := s.Streams.Snapshot(ctx, caller, req.Stream, cursor, at, limit)
	if refusal, ok := divergedResponse(err); ok {
		return peergen.GetSnapshot409JSONResponse(refusal), nil
	}
	switch {
	case errors.Is(err, streamsync.ErrGone):
		return nil, apierror.New(http.StatusGone, "The snapshot is no longer available; take a new one without a cursor")
	case errors.Is(err, streamsync.ErrNoSnapshot):
		return nil, apierror.New(http.StatusNotFound, "This instance takes no snapshots of the stream")
	case err != nil:
		return nil, streamError(err)
	}
	entries := make([]peergen.SnapshotEntry, 0, len(page.Entries))
	for _, en := range page.Entries {
		entries = append(entries, snapshotEntryOf(en))
	}
	out := peergen.GetSnapshot200JSONResponse{
		Origin: page.Origin, Stream: req.Stream, Sequence: page.Sequence, Entries: entries,
		StreamId: page.StreamID, SequenceId: &page.SequenceID, Receipt: optional(page.Receipt),
	}
	if page.Receipt != "" {
		out.ResetForced = &page.ResetForced
	}
	if page.NextCursor != "" {
		out.NextCursor = &page.NextCursor
	}
	if page.FirstCursor != "" {
		out.FirstCursor = &page.FirstCursor
	}
	return out, nil
}

// RequestResync starts a full sync of the stream from the caller, as the
// caller's operator asked of it: its fullSync or forceFullSync names this
// instance among the members it syncs (FED-04).
func (s StreamServer) RequestResync(
	ctx context.Context,
	req peergen.RequestResyncRequestObject,
) (peergen.RequestResyncResponseObject, error) {
	caller, ok := corepeer.Caller(ctx)
	if !ok {
		return nil, apierror.New(http.StatusUnauthorized, notSigned)
	}
	if req.Body == nil {
		return nil, apierror.New(http.StatusBadRequest, "The body is required")
	}
	_, err := s.Streams.FullSync(ctx, caller.InstanceID, req.Stream, req.Body.Forced)
	switch {
	case errors.Is(err, streamsync.ErrNoSnapshot):
		return nil, apierror.New(http.StatusNotFound, "This instance takes no snapshots of the stream")
	case errors.Is(err, kernel.ErrNotFound):
		// The caller verified but its record went since: it exchanges
		// nothing with this instance.
		return nil, streamError(streamsync.ErrNoStream)
	case err != nil:
		return nil, streamError(err)
	}
	return peergen.RequestResync204Response{}, nil
}

// snapshotEntryOf writes a snapshot entry as the wire's.
func snapshotEntryOf(en model.SnapshotEntry) peergen.SnapshotEntry {
	out := peergen.SnapshotEntry{Key: en.Key, Hlc: en.Time.String(), Origin: en.Origin, Deleted: en.Deleted}
	if len(en.Payload) > 0 {
		p := json.RawMessage(en.Payload)
		out.Payload = &p
	}
	if en.BlobSHA256 != "" {
		out.Blob = &peergen.BlobReference{Sha256: en.BlobSHA256, Size: en.BlobSize}
	}
	if en.KeepEvidence {
		out.KeepEvidence = &en.KeepEvidence
	}
	return out
}

// snapshotEntryFrom reads a wire snapshot entry; false when its clock time
// does not parse.
func snapshotEntryFrom(w peergen.SnapshotEntry) (model.SnapshotEntry, bool) {
	t, err := outbox.ParseHLC(w.Hlc)
	if err != nil {
		return model.SnapshotEntry{}, false
	}
	en := model.SnapshotEntry{Key: w.Key, Time: t, Origin: w.Origin, Deleted: w.Deleted}
	if w.Payload != nil && string(*w.Payload) != "null" {
		en.Payload = []byte(*w.Payload)
	}
	if w.Blob != nil {
		en.BlobSHA256, en.BlobSize = w.Blob.Sha256, w.Blob.Size
	}
	// Absent is false: a sender of a protocol minor without the field keeps
	// no evidence, and neither does its receiver.
	en.KeepEvidence = w.KeepEvidence != nil && *w.KeepEvidence
	return en, true
}

// GetBlob serves content a stream the caller receives refers to. The
// answer is streamed: Content-Digest, which the signature covers, is the
// SHA-256 the caller asked for, set before the status, so the signing
// writer signs at once and the content is never held whole in memory.
func (s StreamServer) GetBlob(
	ctx context.Context,
	req peergen.GetBlobRequestObject,
) (peergen.GetBlobResponseObject, error) {
	caller, ok := corepeer.Caller(ctx)
	if !ok {
		return nil, apierror.New(http.StatusUnauthorized, notSigned)
	}
	r, info, err := s.Streams.Blob(ctx, caller, req.Sha256)
	if err != nil {
		return nil, streamError(err)
	}
	return blobAnswer{r: r, size: info.Size, sha256: req.Sha256}, nil
}

type blobAnswer struct {
	r      io.ReadCloser
	size   int64
	sha256 string
}

func (b blobAnswer) VisitGetBlobResponse(w http.ResponseWriter) error {
	defer b.r.Close()
	sum, _ := hex.DecodeString(b.sha256) // Blob checked the form
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(b.size, 10))
	w.Header().Set(corepeer.HeaderContentDigest, corepeer.DigestFromSHA256(sum))
	w.WriteHeader(http.StatusOK)
	_, err := io.Copy(w, b.r)
	return err //nolint:wrapcheck // the writer's own error
}

// streamError is the answer to an engine refusal: 404, 403, 410 or 400 in
// the flat envelope, or the error itself, which the strict error handler
// answers 500 and logs.
func streamError(err error) error {
	switch {
	case errors.Is(err, streamsync.ErrNoStream):
		return apierror.New(http.StatusNotFound, unknownStreamMessage)
	case errors.Is(err, streamsync.ErrRefused):
		return apierror.New(http.StatusForbidden, refusedStreamMessage)
	case errors.Is(err, streamsync.ErrGone):
		return apierror.New(http.StatusGone, "The events after the position have been pruned; a full sync is needed")
	case errors.Is(err, kernel.ErrInvalid):
		return apierror.New(http.StatusBadRequest, invalidMessage(err))
	default:
		return err
	}
}

// invalidMessage is the engine's own account of an invalid request, which
// names only the request's numbers and fields.
func invalidMessage(err error) string { return err.Error() }

func validEntryID(id string) bool {
	return len(id) == 32 && strings.Trim(id, "0123456789abcdef") == ""
}

// entryOf reads one wire event into an outbox entry; false when its clock
// time does not parse.
func entryOf(ev peergen.Event) (outbox.OutboxEntry, bool) {
	t, err := outbox.ParseHLC(ev.Hlc)
	if err != nil {
		return outbox.OutboxEntry{}, false
	}
	en := outbox.OutboxEntry{ID: ev.Id, Seq: ev.Seq, Time: t, EventType: ev.Type}
	if ev.Payload != nil && string(*ev.Payload) != "null" {
		en.Payload = []byte(*ev.Payload)
	}
	if ev.Blob != nil {
		en.BlobSHA256, en.BlobSize = ev.Blob.Sha256, ev.Blob.Size
	}
	return en, true
}

// eventOf writes an outbox entry as a wire event.
func eventOf(en outbox.OutboxEntry) peergen.Event {
	ev := peergen.Event{Id: en.ID, Seq: en.Seq, Hlc: en.Time.String(), Type: en.EventType}
	if len(en.Payload) > 0 {
		p := json.RawMessage(en.Payload)
		ev.Payload = &p
	}
	if en.BlobSHA256 != "" {
		ev.Blob = &peergen.BlobReference{Sha256: en.BlobSHA256, Size: en.BlobSize}
	}
	return ev
}
