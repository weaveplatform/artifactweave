package config

import (
	"fmt"
	"time"
)

// Metrics controls collection and the refresh period of background samplers.
type Metrics struct {
	Enabled         bool          `yaml:"enabled"`
	CollectInterval time.Duration `yaml:"collect_interval"`
}

func defaultMetrics() Metrics {
	return Metrics{Enabled: true, CollectInterval: time.Minute}
}

func (m *Metrics) set(sub, key, value string) error {
	switch sub {
	case "enabled":
		return setBool(&m.Enabled, key, value)
	case "collect_interval":
		return setDuration(&m.CollectInterval, key, value)
	default:
		return fmt.Errorf("%w: %q", ErrUnknownKey, key)
	}
}

func (m Metrics) validate() error {
	if m.CollectInterval < time.Second {
		return fmt.Errorf("%w: metrics.collect_interval %s must be at least 1s", ErrInvalidValue, m.CollectInterval)
	}
	return nil
}
