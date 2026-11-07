package files

import (
	"context"
	"encoding/base64"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestFolderCursorValidation(t *testing.T) {
	owner, parent := uuid.New(), uuid.New()
	good := FolderCursor{Version: 1, OwnerID: owner, ParentID: &parent, Name: "café"}
	encoded := encodeFolderCursor(good)
	decoded, err := decodeFolderCursor(encoded, owner, &parent)
	require.NoError(t, err)
	require.Equal(t, good, decoded)
	for _, tc := range []struct {
		name, raw string
		owner     uuid.UUID
		parent    *uuid.UUID
	}{
		{"garbage", "!", owner, &parent}, {"too_long", strings.Repeat("x", maxFolderCursorBytes+1), owner, &parent},
		{"foreign_owner", encoded, uuid.New(), &parent}, {"wrong_parent", encoded, owner, nil},
		{"trailing_json", base64.RawURLEncoding.EncodeToString([]byte(`{} {}`)), owner, &parent},
		{"unknown_field", base64.RawURLEncoding.EncodeToString([]byte(`{"unknown":1}`)), owner, &parent},
		{"invalid_utf8", base64.RawURLEncoding.EncodeToString([]byte{0xff}), owner, &parent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeFolderCursor(tc.raw, tc.owner, tc.parent)
			requireAppError(t, err, 400, "validation_error")
		})
	}
	for _, mutate := range []func(*FolderCursor){func(c *FolderCursor) { c.Version = 2 }, func(c *FolderCursor) { c.Name = "" }, func(c *FolderCursor) { c.Name = "a\x00b" }, func(c *FolderCursor) { c.Name = strings.Repeat("a", 2049) }} {
		bad := good
		mutate(&bad)
		_, err := decodeFolderCursor(encodeFolderCursor(bad), owner, &parent)
		require.Error(t, err)
	}
}
func TestFolderPageSizeBoundaries(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	owner := testOwner()
	repo.addFolder(owner, "name", nil)
	for _, limit := range []int{0, 1, 1000} {
		page, err := svc.ListFolders(context.Background(), owner, nil, limit, "")
		require.NoError(t, err)
		require.Len(t, page.Items, 1)
		require.Empty(t, page.NextCursor)
	}
	for _, limit := range []int{-1, 1001, int(^uint(0) >> 1)} {
		_, err := svc.ListFolders(context.Background(), owner, nil, limit, "")
		requireAppError(t, err, 400, "validation_error")
	}
}
