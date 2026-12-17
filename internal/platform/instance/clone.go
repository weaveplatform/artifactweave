package instance

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"time"
)

// The sections of a CloneReport, in the order WriteTo prints them.
const (
	// CloneDiscarded counts the records a clone no longer keeps: the
	// original's peer trust, federation state and peer streams.
	CloneDiscarded = "discarded"
	// CloneChanged counts the records a clone keeps in another form.
	CloneChanged = "changed"
	// CloneDisabled names each outbound effect a clone keeps switched off.
	CloneDisabled = "disabled"
)

// Clone is one preparation of a restored copy as an independent clone
// (`artifactweave instance clone`): Old is the identity the copy was
// restored with, New the one that replaces it. BaseURL is the clone's own
// address, "" when the copy stores no base URL; At is when it ran.
type Clone struct {
	Old, New InstanceIdentity
	BaseURL  string
	At       time.Time
}

// NewClone returns the identity that replaces old in a clone: a new
// jfrt@<uuid> id, a new Ed25519 key pair and a new archive namespace, with
// old's id recorded as ClonedFrom and at as ClonedAt. Peers know an instance
// by its id and key, and decision 0024 tells archives apart by namespace, so
// a clone that kept any of the three would still pass for the original.
func NewClone(old InstanceIdentity, at time.Time) (InstanceIdentity, error) {
	return newClone(old, at, rand.Reader)
}

func newClone(old InstanceIdentity, at time.Time, random io.Reader) (InstanceIdentity, error) {
	pub, priv, err := ed25519.GenerateKey(random)
	if err != nil {
		return InstanceIdentity{}, fmt.Errorf("instance identity: %w", err)
	}
	return InstanceIdentity{
		InstanceID:      "jfrt@" + newUUID(),
		PublicKey:       pub,
		PrivateKey:      priv,
		NamespaceID:     newUUID(),
		ProtocolVersion: old.ProtocolVersion,
		ClonedFrom:      old.InstanceID,
		ClonedAt:        at.UTC(),
	}, nil
}

// CloneReport collects what each module's clone hook did, for the operator.
// The zero value is ready to use; it is not safe for concurrent use, which
// the hooks, running one after another in one transaction, never need.
type CloneReport struct {
	lines map[string][]cloneLine
}

type cloneLine struct {
	label string
	count int64
	named bool
}

// Count records n records of label in section; a count of zero is recorded
// too, so the report shows every category the clone checked.
func (r *CloneReport) Count(section, label string, n int64) {
	r.add(section, cloneLine{label: label, count: n})
}

// Name records one named record, such as a disabled replication, in section.
func (r *CloneReport) Name(section, name string) {
	r.add(section, cloneLine{label: name, named: true})
}

func (r *CloneReport) add(section string, l cloneLine) {
	if r.lines == nil {
		r.lines = map[string][]cloneLine{}
	}
	r.lines[section] = append(r.lines[section], l)
}

// Counted returns the count recorded for label in section, summed, and
// whether any was recorded.
func (r *CloneReport) Counted(section, label string) (int64, bool) {
	var (
		n     int64
		found bool
	)
	for _, l := range r.lines[section] {
		if !l.named && l.label == label {
			n, found = n+l.count, true
		}
	}
	return n, found
}

// Names returns the names recorded in section, in the order recorded.
func (r *CloneReport) Names(section string) []string {
	var out []string
	for _, l := range r.lines[section] {
		if l.named {
			out = append(out, l.label)
		}
	}
	return out
}

// WriteSections prints the sections in their fixed order, each a heading
// and one indented line per record; an empty section prints "none".
func (r *CloneReport) WriteSections(w io.Writer) {
	for _, section := range []string{CloneDiscarded, CloneChanged, CloneDisabled} {
		_, _ = fmt.Fprintf(w, "%s:\n", section)
		lines := r.lines[section]
		if len(lines) == 0 {
			_, _ = fmt.Fprintln(w, "  none")
		}
		for _, l := range lines {
			if l.named {
				_, _ = fmt.Fprintf(w, "  %s\n", l.label)
				continue
			}
			_, _ = fmt.Fprintf(w, "  %s: %d\n", l.label, l.count)
		}
	}
}
