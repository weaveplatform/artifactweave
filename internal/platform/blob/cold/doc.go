// Package cold verifies byte copies to the configured archive tier.
// It operates on content addresses. The caller owns the metadata transaction
// that publishes archive records and cold references (decision 0024).
package cold
