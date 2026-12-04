//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/config"
)

func runRecoverAdminTOTP(args []string) error {
	email, err := userEmail("recover-admin-totp", args)
	if err != nil {
		return err
	}
	file, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return errors.New("administrator recovery requires a local TTY")
	}
	defer func() { _ = file.Close() }()
	fd := int(file.Fd())
	foreground, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
	if err != nil || foreground != unix.Getpgrp() {
		return errors.New("administrator recovery requires a foreground local TTY")
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		return errors.New("could not configure the local TTY")
	}

	// Cancellation unwinds the echo change on interruption and terminal hangup.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGTSTP)
	defer stop()
	return withUserDB(ctx, true, func(svc *administration.Service, _ config.Config) error {
		if err := svc.RecoverAdminTOTP(ctx, email, recoveryTTY{file, fd}); err != nil {
			return err
		}
		fmt.Println("Administrator TOTP replaced. Existing sessions were revoked.")
		return nil
	})
}

type recoveryTTY struct {
	file *os.File
	fd   int
}

func (t recoveryTTY) ShowTOTPSecret(secret string) error {
	if _, err := fmt.Fprintf(t.file, "New TOTP secret: %s\nUse a 6-digit, 30-second TOTP authenticator with SHA-1.\n", secret); err != nil {
		return errors.New("could not show the TOTP secret on the local TTY")
	}
	return nil
}

func (t recoveryTTY) ReadSecret(ctx context.Context, prompt string) (_ string, err error) {
	old, err := unix.IoctlGetTermios(t.fd, unix.TCGETS)
	if err != nil {
		return "", errors.New("could not read the local TTY settings")
	}
	hidden := *old
	hidden.Lflag |= unix.ICANON | unix.ISIG
	hidden.Lflag &^= unix.ECHO | unix.ECHONL
	if err := unix.IoctlSetTermios(t.fd, unix.TCSETSF, &hidden); err != nil {
		return "", errors.New("could not disable echo on the local TTY")
	}
	defer func() {
		if restoreErr := unix.IoctlSetTermios(t.fd, unix.TCSETSF, old); restoreErr != nil {
			err = errors.Join(err, errors.New("could not restore the local TTY settings"))
		}
		_, _ = fmt.Fprintln(t.file)
	}()
	if _, err := fmt.Fprint(t.file, prompt); err != nil {
		return "", errors.New("could not prompt on the local TTY")
	}

	var buf [4096]byte
	defer clear(buf[:])
	poll := []unix.PollFd{{Fd: int32(t.fd), Events: unix.POLLIN}} // #nosec G115 -- Linux file descriptors are signed 32-bit integers.
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := unix.Poll(poll, 200)
		if errors.Is(err, unix.EINTR) || n == 0 && err == nil {
			continue
		}
		if err != nil || poll[0].Revents&unix.POLLIN == 0 {
			return "", errors.New("could not read the local TTY")
		}
		n, err = unix.Read(t.fd, buf[:])
		if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
			continue
		}
		if err != nil {
			return "", errors.New("could not read the local TTY")
		}
		if n == 0 || buf[n-1] != '\n' {
			return "", io.ErrUnexpectedEOF
		}
		if n == len(buf) {
			return "", errors.New("terminal input is too long")
		}
		return string(buf[:n-1]), nil
	}
}
