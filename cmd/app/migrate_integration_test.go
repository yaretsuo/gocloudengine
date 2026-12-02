//go:build integration

package main

import (
	"context"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/yaretsuo/gocloudengine/internal/database"
)

func TestMigrationCLIStateCompatibility(t *testing.T) {
	image := os.Getenv("GOCLOUD_TEST_POSTGRES_IMAGE")
	if image == "" {
		image = "postgres:17-alpine"
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	c, err := postgres.Run(ctx, image, postgres.WithDatabase("cli_migration"), postgres.WithUsername("cli_test"), postgres.WithPassword("fixture_only"), postgres.BasicWaitStrategies(), postgresLoopback)
	require.NoError(t, err)
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		require.NoError(t, c.Terminate(stop))
	}()
	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	db, err := database.Open(ctx, dsn)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	run := func(args []string, code int, message string) {
		t.Helper()
		childCtx, stop := context.WithTimeout(ctx, 20*time.Second)
		defer stop()
		command := exec.CommandContext(childCtx, os.Args[0], append([]string{"-test.run=^TestCLIExitHelper$", "--", "migrate"}, args...)...)
		command.Dir = t.TempDir() // Never read the developer's .env.
		command.Env = []string{"PATH=" + os.Getenv("PATH"), "GCE_B7_CLI_HELPER=1", "GOMAXPROCS=2", "GORACE=atexit_sleep_ms=0", "DATABASE_URL=" + dsn}
		output, err := command.CombinedOutput()
		require.NoError(t, childCtx.Err())
		if code == 0 {
			require.NoError(t, err)
		} else {
			var failure *exec.ExitError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, code, failure.ExitCode())
		}
		require.Contains(t, strings.TrimSpace(string(output)), message)
	}
	run([]string{"up"}, 0, "migrations applied")
	run([]string{"version"}, 0, "version=13 dirty=false")
	_, err = db.Exec(`UPDATE schema_migrations SET dirty=true`)
	require.NoError(t, err)
	run([]string{"up"}, 1, "dirty database version 13")
	run([]string{"version"}, 0, "version=13 dirty=true")
	_, err = db.Exec(`UPDATE schema_migrations SET version=-1`)
	require.NoError(t, err)
	run([]string{"version"}, 1, "dirty database version -1")
	run([]string{"down"}, 1, "dirty database version -1")
	run([]string{"force"}, 1, "unknown migrate command")
}

var postgresLoopback = testcontainers.WithHostConfigModifier(func(cfg *container.HostConfig) {
	cfg.PortBindings = network.PortMap{
		network.MustParsePort("5432/tcp"): {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: "0"}},
	}
})
