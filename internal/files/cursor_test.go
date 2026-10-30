package files

import (
	"encoding/base64"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestCursorRoundTrip(t *testing.T) {
	want := Cursor{
		CreatedAt: time.Date(2026, 2, 3, 4, 5, 6, 123456000, time.UTC),
		ID:        uuid.MustParse("11111111-2222-3333-4444-555555555555"),
	}
	encoded := encodeCursor(want)
	got, err := decodeCursor(encoded)
	require.NoError(t, err)
	require.Equal(t, want.CreatedAt.UnixMicro(), got.CreatedAt.UnixMicro())
	require.Equal(t, want.ID, got.ID)
}

func TestDecodeCursorRejectsGarbage(t *testing.T) {
	cases := []string{
		"!!!",
		base64.RawURLEncoding.EncodeToString([]byte("no-separator")),
		base64.RawURLEncoding.EncodeToString([]byte("not-a-number:" + uuid.NewString())),
		base64.RawURLEncoding.EncodeToString([]byte("123:not-a-uuid")),
	}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			_, err := decodeCursor(raw)
			require.Error(t, err)
		})
	}
}
