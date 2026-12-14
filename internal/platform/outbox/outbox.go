package outbox

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ErrInvalidHLC reports a hybrid logical clock value that does not parse.
var ErrInvalidHLC = errors.New("invalid hybrid logical clock value")

// HLC is a hybrid logical clock timestamp (Kulkarni et al., 2014): physical
// milliseconds plus a logical counter. It orders events across instances
// whose wall clocks disagree, which last-writer-wins needs (decision 0021).
type HLC struct {
	Wall    int64 // Unix milliseconds
	Logical uint32
}

// Compare orders two timestamps.
func (h HLC) Compare(o HLC) int {
	switch {
	case h.Wall != o.Wall:
		return sign64(h.Wall - o.Wall)
	case h.Logical != o.Logical:
		if h.Logical < o.Logical {
			return -1
		}
		return 1
	default:
		return 0
	}
}

// sign64 is only called with a non-zero difference.
func sign64(n int64) int {
	if n < 0 {
		return -1
	}
	return 1
}

// Next is the timestamp of a local event after h at physical time now.
func (h HLC) Next(now time.Time) HLC {
	pt := now.UnixMilli()
	if pt > h.Wall {
		return HLC{Wall: pt}
	}
	return HLC{Wall: h.Wall, Logical: h.Logical + 1}
}

// Merge is the timestamp of receiving remote at physical time now, so the
// local clock never runs behind anything it has seen.
func (h HLC) Merge(remote HLC, now time.Time) HLC {
	pt := now.UnixMilli()
	wall := max(h.Wall, remote.Wall, pt)
	switch {
	//nolint:gocritic // Both clocks at the merged wall time: the clock rule's first case, not a typo.
	case wall == h.Wall && wall == remote.Wall:
		return HLC{Wall: wall, Logical: max(h.Logical, remote.Logical) + 1}
	case wall == h.Wall:
		return HLC{Wall: wall, Logical: h.Logical + 1}
	case wall == remote.Wall:
		return HLC{Wall: wall, Logical: remote.Logical + 1}
	default:
		return HLC{Wall: wall}
	}
}

// String renders the timestamp as fixed-width hex, so the text form sorts the
// same way Compare does and can be stored in an indexed column.
//
//nolint:gosec // Unix milliseconds after 1970 are not negative; ParseHLC converts back bit for bit.
func (h HLC) String() string { return fmt.Sprintf("%016x.%08x", uint64(h.Wall), h.Logical) }

// ParseHLC reads the String form. Text that is not 16 and 8 hex digits
// around a dot gives an error that wraps ErrInvalidHLC.
func ParseHLC(s string) (HLC, error) {
	wall, logical, ok := strings.Cut(s, ".")
	if !ok || len(wall) != 16 || len(logical) != 8 {
		return HLC{}, fmt.Errorf("%w: %q", ErrInvalidHLC, s)
	}
	w, err := strconv.ParseUint(wall, 16, 64)
	if err != nil {
		return HLC{}, fmt.Errorf("%w: %q", ErrInvalidHLC, s)
	}
	l, err := strconv.ParseUint(logical, 16, 32)
	if err != nil {
		return HLC{}, fmt.Errorf("%w: %q", ErrInvalidHLC, s)
	}
	//nolint:gosec // The inverse of String's uint64(h.Wall), so every String form reads back.
	return HLC{Wall: int64(w), Logical: uint32(l)}, nil
}

// OutboxEntry is one change queued for peers, written in the same
// transaction as the change it records. (Origin, Stream, Seq) is unique and
// Seq is gap-free per stream, which lets a receiver detect a missing batch.
// BlobSHA256 is set for content events; receivers pull the blob.
type OutboxEntry struct {
	ID, PrevID string
	Origin     string
	Stream     string
	Seq        int64
	Time       HLC
	EventType  string
	Payload    []byte
	BlobSHA256 string
	BlobSize   int64
	Created    time.Time
}

// EventWithheld is the event type of an entry kept from a peer: a
// Selector's for one peer, or Withhold's for every peer. It keeps the
// entry's sequence and clock time and carries nothing else, so the peer's
// position still moves past it and a receiver, which skips a type it does
// not subscribe to, applies nothing. The string is on the wire, so it never
// changes.
const EventWithheld = "stream.withheld"

// Withheld is en as a peer that does not receive it is sent it.
func Withheld(en OutboxEntry) OutboxEntry {
	return OutboxEntry{
		ID: en.ID, PrevID: en.PrevID, Stream: en.Stream, Origin: en.Origin, Seq: en.Seq, Time: en.Time, Created: en.Created,
		EventType: EventWithheld,
	}
}

// ValidStream checks that stream names a peer stream that Withhold and
// DeleteStream may change: not empty, and not ModuleEventStream, whose
// consumers keep their own positions.
func ValidStream(stream string) error {
	if stream == "" || stream == ModuleEventStream {
		return fmt.Errorf("stream %q cannot be withheld or deleted: %w", stream, kernel.ErrInvalid)
	}
	return nil
}

// NewID identifies an entry or stream independently of the event contents.
// A subsequent write after a restore must have a different identity even
// when it repeats the exact same event.
func NewID() string {
	var id [16]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// StreamHead survives pruning, retaining the identity of the last entry.
// A healthy peer can follow one stream renewal without taking a snapshot.
type StreamHead struct {
	Origin, Stream                     string
	LastSeq                            int64
	StreamID, PreviousStreamID, LastID string
}

// StreamPosition identifies one point on a stream.
type StreamPosition struct {
	Receipt  string
	StreamID string
	Seq      int64
	ID       string
}

// PeerCursor is the highest sequence a peer has acknowledged on a stream,
// and the highest sent to it. SentSeq can trail AckedSeq: a snapshot moves
// AckedSeq past entries never sent one by one.
type PeerCursor struct {
	ResetForced, NoticePending   bool
	NoticeStreamID               string
	NoticeSeq                    int64
	ResetCheckpoint              StreamPosition
	DivergedAt, ResetRequestedAt time.Time
	PeerInstanceID               string
	Stream                       string
	AckedSeq                     int64
	SentSeq                      int64
	LastSent                     time.Time
	LastError                    string
}

// Behind is how many entries the peer still has to apply, given the
// stream's head sequence.
func (c PeerCursor) Behind(head int64) int64 { return max(head-c.AckedSeq, 0) }

// Delivery is where one entry stands with a peer, read from the peer's
// cursor alone.
type Delivery string

// The deliveries of an entry, in the order Of checks them.
const (
	// DeliveryAcknowledged: the peer applied the entry.
	DeliveryAcknowledged Delivery = "acknowledged"
	// DeliveryFailed: the entry is not acknowledged and the last attempt to
	// deliver the stream to the peer failed.
	DeliveryFailed Delivery = "failed"
	// DeliverySent: the entry was sent and is not acknowledged yet.
	DeliverySent Delivery = "sent"
	// DeliveryQueued: the entry waits to be sent.
	DeliveryQueued Delivery = "queued"
)

// Of is where the entry at seq stands with the peer. An acknowledgement
// outranks a later failure, which concerns only what the peer has not
// applied; a failure outranks having been sent, since the error is why the
// entry is still unacknowledged.
func (c PeerCursor) Of(seq int64) Delivery {
	switch {
	case seq <= c.AckedSeq:
		return DeliveryAcknowledged
	case c.LastError != "":
		return DeliveryFailed
	case seq <= c.SentSeq:
		return DeliverySent
	default:
		return DeliveryQueued
	}
}

// Sent raises SentSeq to seq and never lowers it, so recording an earlier
// batch late cannot undo a later one's.
func (c *PeerCursor) Sent(seq int64) { c.SentSeq = max(c.SentSeq, seq) }

// AppliedMarker is the receiver's record of the last sequence applied from
// one origin's stream, updated in the apply transaction so a retried batch is
// idempotent.
type AppliedMarker struct {
	Receipt          string
	StreamID, LastID string
	DivergedAt       time.Time
	DivergedMessage  string
	Origin           string
	Stream           string
	LastSeq          int64
}

// Position identifies the last entry the receiver applied.
func (m AppliedMarker) Position() StreamPosition {
	return StreamPosition{StreamID: m.StreamID, Seq: m.LastSeq, ID: m.LastID, Receipt: m.Receipt}
}

// Expect is the sequence the next batch must start at.
func (m AppliedMarker) Expect() int64 { return m.LastSeq + 1 }

// FailedBlobFetch records content a receiver could not fetch from a peer; it
// backs the federation failed-binary APIs and is retried with back-off.
type FailedBlobFetch struct {
	Stream      string
	SHA256      string
	SHA1        string
	RepoKey     string
	FirstFailed time.Time
	Failures    int
	LastError   string
}
