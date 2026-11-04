package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/maintenance"
)

func TestFsckCLIRejectsDeletionBeforeConfiguration(t *testing.T) {
	// The exact sentinel also proves failure occurs before config/DB/storage.
	for _, args := range [][]string{{"--delete-orphans"}, {"--delete-orphans", "--grace=0"}} {
		require.ErrorIs(t, runFsck(args), maintenance.ErrDestructiveFsckDisabled)
	}
}
