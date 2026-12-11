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

// Server holds the HTTP connection and request-header limits.
type Server struct {
	ReadHeaderTimeout time.Duration `yaml:"read_header_timeout"`
	IdleTimeout       time.Duration `yaml:"idle_timeout"`
	MaxHeaderBytes    ByteSize      `yaml:"max_header_bytes"`
}

var serverKeys = []string{
	"server.read_header_timeout",
	"server.idle_timeout",
	"server.max_header_bytes",
}

func setServer(s *Server, sub, key, value string) error {
	switch sub {
	case "read_header_timeout":
		return setDuration(&s.ReadHeaderTimeout, key, value)
	case "idle_timeout":
		return setDuration(&s.IdleTimeout, key, value)
	case "max_header_bytes":
		return setByteSize(&s.MaxHeaderBytes, key, value)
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
	return errs
}
