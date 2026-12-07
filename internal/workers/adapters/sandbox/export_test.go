package sandbox

import "time"

// PoolEvent is what ObservePool reports: a helper start, a frame sent, a
// breach received or a kill.
type PoolEvent = poolEvent

// ObservePool makes p report its events to f. Call it before p is used.
func ObservePool(p *Pool, f func(PoolEvent)) { p.observe = f }

// SetReadyTimeout shortens the wait for a new helper's Ready frame, so the
// start-failure test need not wait 10 s per start.
func SetReadyTimeout(p *Pool, d time.Duration) { p.readyTimeout = d }
