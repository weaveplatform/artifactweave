package config

import (
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/golang"
)

// Go configures the Go format.
type Go struct {
	SumDB GoSumDB `yaml:"sumdb"`
}

// GoSumDB configures the checksum database proxy, as 7.x's
// artifactory.go.sumdb.enabled and artifactory.go.sumdb.url.override do.
type GoSumDB struct {
	// Enabled answers sumdb/sum.golang.org/ below a Go repository; off,
	// every such path answers 404, and the go command asks the database
	// itself.
	Enabled bool `yaml:"enabled"`
	// URL is where the database is asked. One on a private address also
	// needs its origin in remote.allowed_private_origins.
	URL string `yaml:"url"`
}

func setGo(g *Go, sub, key, value string) error {
	// The boolean keys are set by boolKeys.
	if sub != "sumdb.url" {
		return fmt.Errorf("%w: %q", ErrUnknownKey, key)
	}
	g.SumDB.URL = value
	return nil
}

func (g Go) validate() []error {
	if err := golang.CheckSumDBURL(g.SumDB.URL); err != nil {
		return []error{fmt.Errorf("%w: go.sumdb.url: %w", ErrInvalidValue, err)}
	}
	return nil
}
