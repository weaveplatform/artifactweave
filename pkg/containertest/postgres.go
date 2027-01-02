package containertest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// postgresDigest pins postgres:17-alpine, the multi-platform index digest,
// used by both the shared SQL harness and isolated servers; bump it
// deliberately, here only, and check the second source serves it.
const postgresDigest = "sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73"

// PostgresImage is PostgreSQL 17 on Alpine.
const PostgresImage = "postgres:17-alpine@" + postgresDigest

// postgresSources: mirror.gcr.io, Google's cache of Docker Hub, served the
// digest when it was pinned (checked 2026-11-24).
var postgresSources = []string{PostgresImage, "mirror.gcr.io/library/postgres@" + postgresDigest}

// PostgresEndpoint addresses a PostgreSQL server of its own.
type PostgresEndpoint struct {
	// DSN connects to the server's maintenance database as its superuser,
	// with sslmode=disable; a caller creates the databases it needs there.
	DSN string
	// ContainerID names the container, for Removed.
	ContainerID string
}

// Postgres starts a PostgreSQL server for t alone and removes it when t
// ends, or skips t where Docker cannot run Linux containers.
// internal/platform/sql/sqltest's PostgresDSN shares one server across a test
// binary instead; this one is for a caller that must prove it leaves no
// container behind.
func Postgres(t *testing.T) PostgresEndpoint {
	t.Helper()
	RequireLinux(t)
	ep, stop, err := RunPostgres(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	return ep
}

// ResolvePostgresImage ensures the pinned PostgreSQL image is present on the
// engine, trying its byte-identical sources in order, and returns its reference.
// Callers that configure their own PostgreSQL container use the same checked
// pull as RunPostgres.
func ResolvePostgresImage(ctx context.Context) (string, error) {
	return requireImage(ctx, postgresSources...)
}

// RunPostgres starts a PostgreSQL server and returns its endpoint and a
// function that removes it, for callers without a *testing.T; check
// CheckLinux first. It returns once the server accepts connections.
func RunPostgres(ctx context.Context) (PostgresEndpoint, func(), error) {
	image, err := ResolvePostgresImage(ctx)
	if err != nil {
		return PostgresEndpoint{}, nil, fmt.Errorf("start postgres: %w", err)
	}
	return runPostgres(ctx, image)
}

func runPostgres(ctx context.Context, image string) (PostgresEndpoint, func(), error) {
	ctr, err := tcpostgres.Run(ctx, image,
		tcpostgres.WithDatabase("postgres"),
		tcpostgres.WithUsername("aw"),
		tcpostgres.WithPassword("aw"),
		// Each artifactweave server keeps 25 connections open from its start, and
		// PostgreSQL's default of 100 would leave a cluster of three with a
		// fourth, a restored clone, nothing for the scenario's own queries.
		testcontainers.WithCmdArgs("-c", "max_connections=256"),
		tcpostgres.BasicWaitStrategies(),
	)
	stop := func() { _ = testcontainers.TerminateContainer(ctr) }
	if err != nil {
		stop()
		return PostgresEndpoint{}, nil, fmt.Errorf("start postgres: %w", err)
	}
	dsn, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		stop()
		return PostgresEndpoint{}, nil, fmt.Errorf("postgres endpoint: %w", err)
	}
	return PostgresEndpoint{DSN: dsn, ContainerID: ctr.GetContainerID()}, stop, nil
}

// Removed returns nil once the engine no longer has the container id names,
// and an error naming it while the engine still has it, running or not.
func Removed(ctx context.Context, id string) error {
	cli, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		return fmt.Errorf("docker client: %w", err)
	}
	defer func() { _ = cli.Close() }()
	_, err = cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	switch {
	case cerrdefs.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("inspect container %s: %w", id, err)
	default:
		return errors.New("container " + id + " is still present")
	}
}

// Exec runs argv inside this fixture's container, combining its standard output and error.
func (e PostgresEndpoint) Exec(ctx context.Context, argv ...string) (string, error) {
	cli, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		return "", fmt.Errorf("docker client: %w", err)
	}
	defer func() { _ = cli.Close() }()
	process, err := cli.ExecCreate(ctx, e.ContainerID, client.ExecCreateOptions{
		Cmd: argv, AttachStdout: true, AttachStderr: true,
	})
	if err != nil {
		return "", fmt.Errorf("create postgres command: %w", err)
	}
	stream, err := cli.ExecAttach(ctx, process.ID, client.ExecAttachOptions{})
	if err != nil {
		return "", fmt.Errorf("attach postgres command: %w", err)
	}
	defer stream.Close()
	stop := context.AfterFunc(ctx, func() { _ = stream.Conn.Close() })
	defer stop()
	options := tcexec.ProcessOptions{Reader: stream.Reader}
	tcexec.Multiplexed().Apply(&options)
	data, err := io.ReadAll(options.Reader)
	out := string(data)
	if err != nil {
		return out, fmt.Errorf("read postgres command: %w", err)
	}
	// Docker can close the stream before it marks the process stopped.
	for {
		state, err := cli.ExecInspect(ctx, process.ID, client.ExecInspectOptions{})
		if err != nil {
			return out, fmt.Errorf("inspect postgres command: %w", err)
		}
		if !state.Running {
			if state.ExitCode != 0 {
				return out, fmt.Errorf("postgres command exit %d: %s", state.ExitCode, out)
			}
			return out, nil
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
