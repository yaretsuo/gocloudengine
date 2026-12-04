//go:build integration

package integration

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/auth"
)

func TestRC33RecoveryCLIUsesControllingTTY(t *testing.T) {
	binary := rc33BuildCLI(t)
	f := newRC33DB(t, true)
	root := t.TempDir()
	account := rc33User(t, f.admin, "tty@example.com")
	require.NoError(t, administration.New(f.admin).PromoteAdmin(t.Context(), account.Email))
	_, err := f.admin.Exec(`UPDATE users SET otp_secret=$2 WHERE id=$1`, account.ID, b4Secret)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	args := []string{"recover-admin-totp", "--email", account.Email}
	cmd := rc33CLI(ctx, binary, root, f.dsn, testPassword, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	output, err := cmd.CombinedOutput()
	require.Error(t, err)
	require.Contains(t, string(output), "requires a local TTY")
	require.NotContains(t, string(output), testPassword)

	lock, err := os.OpenFile(filepath.Join(root, ".gce-deploy.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	defer func() { _ = lock.Close() }()
	require.NoError(t, unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB))
	runRC33RecoveryPTY(ctx, t, binary, root, f.dsn, true, args)
	require.NoError(t, unix.Flock(int(lock.Fd()), unix.LOCK_UN))
	runRC33RecoveryPTY(ctx, t, binary, root, f.dsn, false, args)
	require.Equal(t, 1, rc33AuditCount(t, f.admin, "recover_admin_totp"))
}

func runRC33RecoveryPTY(ctx context.Context, t *testing.T, binary, root, dsn string, busy bool, args []string) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	require.NoError(t, err)
	defer func() { _ = master.Close() }()
	require.NoError(t, unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0))
	number, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	require.NoError(t, err)
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|unix.O_NOCTTY, 0)
	require.NoError(t, err)
	defer func() { _ = slave.Close() }()

	cmd := rc33CLI(ctx, binary, root, dsn, "", args...)
	cmd.Stdin = slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	require.NoError(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	reader := bufio.NewReader(master)
	if busy {
		require.Error(t, cmd.Wait())
		require.Contains(t, output.String(), "lock deployment storage")
		return
	}
	readUntil := func(suffix string) string {
		t.Helper()
		var result strings.Builder
		for result.Len() < 4096 {
			b, err := reader.ReadByte()
			require.NoError(t, err, "TTY closed before the expected prompt")
			result.WriteByte(b)
			if strings.HasSuffix(result.String(), suffix) {
				return result.String()
			}
		}
		t.Fatal("terminal prompt not found")
		return ""
	}
	readUntil("Current administrator password: ")
	_, err = fmt.Fprintln(master, testPassword)
	require.NoError(t, err)
	intro := readUntil("New TOTP secret: ")
	require.False(t, strings.Contains(intro, testPassword), "password echoed on the terminal")
	line, err := reader.ReadString('\n')
	require.NoError(t, err)
	secret := strings.TrimSpace(line)
	readUntil("Code from the new authenticator: ")
	code, err := auth.NewTOTP(secret).GenerateCode()
	require.NoError(t, err)
	_, err = fmt.Fprintln(master, code)
	require.NoError(t, err)
	require.NoError(t, cmd.Wait())
	require.Contains(t, output.String(), "Administrator TOTP replaced")
	require.False(t, strings.Contains(output.String(), testPassword) ||
		strings.Contains(output.String(), secret) || strings.Contains(output.String(), code),
		"credentials leaked to stdout or stderr")
	attrs, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	require.NoError(t, err)
	require.NotZero(t, attrs.Lflag&unix.ECHO, "terminal echo was not restored")
}
