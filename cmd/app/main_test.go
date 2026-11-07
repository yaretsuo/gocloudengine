package main

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Subprocess entry exercises main's real os.Exit mapping without connecting DB.
func TestCLIExitHelper(t *testing.T) {
	if os.Getenv("GCE_B7_CLI_HELPER") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			os.Args = append([]string{"app"}, os.Args[i+1:]...)
			main()
			os.Exit(0)
		}
	}
	t.Fatal("missing helper argument separator")
}

func TestCLIProcessExitCodes(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		code    int
		message string
	}{
		{nil, 1, "command is required"}, {[]string{"unknown"}, 1, "unknown command"},
		{[]string{"version"}, 0, "dev"}, {[]string{"serve", "--help"}, 0, "Usage"},
		{[]string{"serve", "--invalid-flag"}, 1, "flag provided but not defined"},
		{[]string{"fsck", "--delete-orphans"}, 1, "destructive fsck is disabled"},
		{[]string{"fsck", "--batch=0"}, 1, "invalid fsck"},
		{[]string{"healthcheck", "--invalid-flag"}, 1, "flag provided but not defined"},
	} {
		t.Run(strings.Join(tc.args, "_"), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestCLIExitHelper$", "--"}, tc.args...)...)
			command.Dir = t.TempDir()
			command.Env = []string{"PATH=" + os.Getenv("PATH"), "GCE_B7_CLI_HELPER=1", "GORACE=atexit_sleep_ms=0"}
			output, err := command.CombinedOutput()
			require.NoError(t, ctx.Err(), "CLI subprocess must terminate")
			if tc.code == 0 {
				require.NoError(t, err)
			} else {
				var exit *exec.ExitError
				require.ErrorAs(t, err, &exit)
				require.Equal(t, tc.code, exit.ExitCode())
			}
			require.Contains(t, string(output), tc.message)
		})
	}
}
