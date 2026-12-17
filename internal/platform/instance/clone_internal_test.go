package instance

import (
	"errors"
	"testing"
	"testing/iotest"
	"time"
)

// A key pair that cannot be drawn fails the clone's identity.
func TestUnitNewCloneKeyFails(t *testing.T) {
	broken := errors.New("no entropy")
	if _, err := newClone(InstanceIdentity{}, time.Now(), iotest.ErrReader(broken)); !errors.Is(err, broken) {
		t.Fatalf("got %v", err)
	}
}
