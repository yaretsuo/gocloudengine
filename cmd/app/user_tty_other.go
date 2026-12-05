//go:build !linux

package main

import "errors"

func runRecoverAdminTOTP(args []string) error {
	if _, err := userEmail("recover-admin-totp", args); err != nil {
		return err
	}
	return errors.New("administrator recovery requires a Linux local TTY")
}
