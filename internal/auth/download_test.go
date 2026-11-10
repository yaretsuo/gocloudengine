package auth

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestDownloadGrantRequiresLiveSessionValidation(t *testing.T) {
	i := testIssuer()
	raw, _, err := i.Issue(uuid.New())
	require.NoError(t, err)
	_, err = i.GrantDownload(t.Context(), raw)
	require.ErrorIs(t, err, ErrInvalidToken)
	require.ErrorIs(t, i.ValidateDownload(t.Context(), DownloadGrant{}), ErrInvalidToken)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, i.ValidateDownload(ctx, DownloadGrant{}), context.Canceled)
	require.True(t, (DownloadGrant{}).Expires().IsZero())
}
