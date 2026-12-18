package config

import (
	"fmt"
	"time"
)

// Webhooks holds the webhooks.* delivery settings (owner decision 8): the
// Event service's documented defaults (system.yaml event.webhooks
// retryCount, retryWaitMillis and timeoutMillis, and
// event.security.blacklist.enabled), each configurable. They must match
// notifications/core/delivery's DefaultRetryCount, DefaultRetryWait and
// DefaultTimeout.
type Webhooks struct {
	// RetryCount is how many tries one event gets, the first included.
	RetryCount int           `yaml:"retry_count"`
	RetryWait  time.Duration `yaml:"retry_wait"`
	Timeout    time.Duration `yaml:"timeout"`
	// AllowPrivateTargets lets a receiver resolve to a loopback, private,
	// link-local or unique-local address, which is refused by default.
	AllowPrivateTargets bool `yaml:"allow_private_targets"`
	// TroubleshootingEnabled keeps troubleshooting records, off by
	// default as JFrog's self-managed event.webhooks.troubleshooting.enabled
	// is.
	TroubleshootingEnabled bool `yaml:"troubleshooting_enabled"`
}

func defaultWebhooks() Webhooks {
	return Webhooks{RetryCount: 5, RetryWait: 10 * time.Second, Timeout: 30 * time.Second}
}

// webhookKeys are the webhooks.* keys, in the configuration reference's
// order.
var webhookKeys = []string{
	"webhooks.retry_count",
	"webhooks.retry_wait",
	"webhooks.timeout",
	"webhooks.allow_private_targets",
	"webhooks.troubleshooting_enabled",
}

func setWebhooks(w *Webhooks, sub, key, value string) error {
	switch sub {
	case "retry_count":
		return setInt(&w.RetryCount, key, value)
	case "retry_wait":
		return setDuration(&w.RetryWait, key, value)
	case "timeout":
		return setDuration(&w.Timeout, key, value)
	case "allow_private_targets":
		return setBool(&w.AllowPrivateTargets, key, value)
	case "troubleshooting_enabled":
		return setBool(&w.TroubleshootingEnabled, key, value)
	default:
		return fmt.Errorf("%w: %q", ErrUnknownKey, key)
	}
}

func (w Webhooks) validate() []error {
	var errs []error
	if w.RetryCount < 1 {
		errs = append(errs, fmt.Errorf("%w: webhooks.retry_count must be at least 1", ErrInvalidValue))
	}
	if w.RetryWait <= 0 {
		errs = append(errs, fmt.Errorf("%w: webhooks.retry_wait must be more than zero", ErrInvalidValue))
	}
	if w.Timeout <= 0 {
		errs = append(errs, fmt.Errorf("%w: webhooks.timeout must be more than zero", ErrInvalidValue))
	}
	return errs
}
