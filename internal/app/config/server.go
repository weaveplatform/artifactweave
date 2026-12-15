package config

import (
	"fmt"
	"time"
)

// DefaultServerReadHeaderTimeout must equal the 10 s that serve used before.
const DefaultServerReadHeaderTimeout = 10 * time.Second

// DefaultServerMaxHeaderBytes must equal http.DefaultMaxHeaderBytes (1 MiB),
// the limit serve used before.
const DefaultServerMaxHeaderBytes ByteSize = 1 << 20

// DefaultServerManagementBodyLimit must equal the middleware package's ManagementBodyLimit.
const DefaultServerManagementBodyLimit ByteSize = 64 << 20

// DefaultServerBodyTimeout protects request permits while a bounded body arrives.
const DefaultServerBodyTimeout = 5 * time.Minute

// DefaultServerDrainTimeout must equal the 10 s constant it replaces so
// existing deployments retain their shutdown budget.
const DefaultServerDrainTimeout = 10 * time.Second

// Server holds HTTP connection, request size and shutdown limits.
type Server struct {
	ReadHeaderTimeout   time.Duration `yaml:"read_header_timeout"`
	IdleTimeout         time.Duration `yaml:"idle_timeout"`
	MaxHeaderBytes      ByteSize      `yaml:"max_header_bytes"`
	ManagementBodyLimit ByteSize      `yaml:"management_body_limit"`
	DrainTimeout        time.Duration `yaml:"drain_timeout"`
	ShutdownDelay       time.Duration `yaml:"shutdown_delay"`
	// Zero disables the deadline. Only Default supplies the five-minute value.
	BodyTimeout time.Duration `yaml:"body_timeout"`
}

var serverKeys = []string{
	"server.read_header_timeout",
	"server.idle_timeout",
	"server.max_header_bytes",
	"server.management_body_limit",
	"server.drain_timeout",
	"server.shutdown_delay",
	"server.body_timeout",
}

func setServer(s *Server, sub, key, value string) error {
	switch sub {
	case "read_header_timeout":
		return setDuration(&s.ReadHeaderTimeout, key, value)
	case "idle_timeout":
		return setDuration(&s.IdleTimeout, key, value)
	case "management_body_limit":
		return setByteSize(&s.ManagementBodyLimit, key, value)
	case "max_header_bytes":
		return setByteSize(&s.MaxHeaderBytes, key, value)
	case "drain_timeout":
		return setDuration(&s.DrainTimeout, key, value)
	case "shutdown_delay":
		return setDuration(&s.ShutdownDelay, key, value)
	case "body_timeout":
		return setDuration(&s.BodyTimeout, key, value)
	default:
		return fmt.Errorf("%w: %q", ErrUnknownKey, key)
	}
}

func (s Server) validate() []error {
	var errs []error
	// Zero would remove the only deadline for clients that never finish
	// sending headers. The upper bound keeps the wait to five minutes.
	if s.ReadHeaderTimeout < time.Second || s.ReadHeaderTimeout > 5*time.Minute {
		errs = append(errs, fmt.Errorf("%w: server.read_header_timeout must be between 1s and 5m", ErrInvalidValue))
	}
	// Zero preserves indefinite keep-alive. A configured deadline gives the
	// client at least a second to reuse the connection and caps the wait at a day.
	if s.IdleTimeout != 0 && (s.IdleTimeout < time.Second || s.IdleTimeout > 24*time.Hour) {
		errs = append(errs, fmt.Errorf("%w: server.idle_timeout must be 0s or between 1s and 24h", ErrInvalidValue))
	}
	// Below 8 KiB, the smallest limit JFrog documents [D], requests accepted
	// by 7.x could be refused. The local 16 MiB ceiling limits how much each
	// connection may buffer.
	if s.MaxHeaderBytes < 8<<10 || s.MaxHeaderBytes > 16<<20 {
		errs = append(errs, fmt.Errorf("%w: server.max_header_bytes must be between 8KiB and 16MiB", ErrInvalidValue))
	}
	// These are local bounds. Ordinary build-info and batch repository requests
	// can need 1 MiB, and strict JSON decoding buffers the body in memory.
	// Above 1 GiB a few concurrent decodes could exhaust memory.
	if s.ManagementBodyLimit < 1<<20 || s.ManagementBodyLimit > 1<<30 {
		errs = append(errs, fmt.Errorf("%w: server.management_body_limit must be between 1MiB and 1GiB", ErrInvalidValue))
	}
	// A zero drain would cancel every active request immediately. A zero
	// delay just closes the listener without waiting for load balancers.
	if s.DrainTimeout < time.Second || s.DrainTimeout > time.Hour {
		errs = append(errs, fmt.Errorf("%w: server.drain_timeout must be between 1s and 1h", ErrInvalidValue))
	}
	if s.ShutdownDelay < 0 || s.ShutdownDelay > 5*time.Minute {
		errs = append(errs, fmt.Errorf("%w: server.shutdown_delay must be between 0s and 5m", ErrInvalidValue))
	}
	if s.BodyTimeout != 0 && (s.BodyTimeout < time.Second || s.BodyTimeout > time.Hour) {
		errs = append(errs, fmt.Errorf("%w: server.body_timeout must be 0s or between 1s and 1h", ErrInvalidValue))
	}
	return errs
}
