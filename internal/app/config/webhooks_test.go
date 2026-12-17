package config

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestUnitWebhooksDefaultsAreTheEventServices(t *testing.T) {
	// TroubleshootingEnabled is false, as self-managed 7.x ships it.
	if got := Default().Webhooks; got != (Webhooks{RetryCount: 5, RetryWait: 10 * time.Second, Timeout: 30 * time.Second}) {
		t.Fatalf("defaults %+v", got)
	}
}

func TestUnitWebhooksValidate(t *testing.T) {
	cfg := Default()
	cfg.Webhooks = Webhooks{}
	err := cfg.Validate()
	for _, key := range []string{"webhooks.retry_count", "webhooks.retry_wait", "webhooks.timeout"} {
		if err == nil || !strings.Contains(err.Error(), key) || !errors.Is(err, ErrInvalidValue) {
			t.Errorf("%s: %v", key, err)
		}
	}
	if err := setWebhooks(&cfg.Webhooks, "other", "webhooks.other", "1"); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("unknown key: %v", err)
	}
}
