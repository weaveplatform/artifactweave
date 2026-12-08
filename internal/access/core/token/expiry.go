package token

import (
	"context"
	"fmt"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// The expiry sweep's design (HOOK-08). JFrog documents BEFORE_TOKEN_EXPIRY
// only as "Triggers before a token expires", with the example of a message
// sent 24 hours before; when it runs and how tokens are batched are [I].
const (
	// ExpiryWindow is how far ahead the sweep looks: a token is announced
	// once it expires within the next 24 hours [I].
	ExpiryWindow = 24 * time.Hour
	// ExpiryBatch is the most tokens one BEFORE_TOKEN_EXPIRY run receives
	// [I], which keeps its payload far below the 100 KiB a worker takes in.
	ExpiryBatch = 100
)

// SweepExpiry announces every stored token that expires within
// ExpiryWindow and was not announced before to the BEFORE_TOKEN_EXPIRY
// workers, ExpiryBatch tokens at a time, and returns how many it
// announced. Each batch is one transaction: it marks the tokens notified
// and has the gate stage the workers' runs, so a token is announced once
// across sweeps and instances, and the runs commit with the marks. No
// worker runs inside it (baseline rule 13): the gate only queues work.
// fence, when not nil, is called last in each transaction (the platform
// scheduler's Trigger.Fence). Without a worker of the action the sweep
// reads nothing.
func (s *Service) SweepExpiry(ctx context.Context, fence func(context.Context) error) (int, error) {
	b := s.wants(ctx, accessapi.ActionBeforeTokenExpiry)
	if b == nil {
		return 0, nil
	}
	announced := 0
	for {
		now := s.now()
		read, marked := 0, 0
		err := s.st.Tx(ctx, func(ctx context.Context) error {
			due, err := s.st.Tokens().ExpiringUnnotified(ctx, now, now.Add(ExpiryWindow), ExpiryBatch)
			if err != nil {
				return fmt.Errorf("read the tokens about to expire: %w", err)
			}
			read = len(due)
			batch := make([]accessapi.GatedToken, 0, len(due))
			for _, rec := range due {
				ok, err := s.st.Tokens().MarkExpiryNotified(ctx, rec.ID, now)
				if err != nil {
					return fmt.Errorf("mark token %s announced: %w", rec.ID, err)
				}
				// Another sweep announced it since the read.
				if ok {
					batch = append(batch, GatedToken(rec))
				}
			}
			if len(batch) > 0 {
				if err := b.g.BeforeExpiry(ctx, batch); err != nil {
					return fmt.Errorf("stage %s: %w", accessapi.ActionBeforeTokenExpiry, err)
				}
			}
			marked = len(batch)
			if fence != nil {
				return fence(ctx)
			}
			return nil
		})
		if err != nil {
			return announced, fmt.Errorf("token: expiry sweep: %w", err)
		}
		announced += marked
		// Every token read is now marked, by this sweep or another, so the
		// next read starts past them; a short batch was the last.
		if read < ExpiryBatch {
			return announced, nil
		}
	}
}
