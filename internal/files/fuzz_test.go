package files

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
)

func FuzzFolderCursor(f *testing.F) {
	owner := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	f.Add(encodeFolderCursor(FolderCursor{Version: 1, OwnerID: owner, Name: "папка"}))
	f.Add("invalid")
	f.Fuzz(func(t *testing.T, encoded string) {
		if len(encoded) > 8192 {
			return
		}
		cursor, err := decodeFolderCursor(encoded, owner, nil)
		if err != nil {
			return
		}
		round, err := decodeFolderCursor(encodeFolderCursor(cursor), owner, nil)
		if err != nil || round.Name != cursor.Name {
			t.Fatal("cursor round trip")
		}
		if _, err := decodeFolderCursor(encoded, uuid.Nil, nil); err == nil {
			t.Fatal("cursor scope escaped")
		}
	})
}

func FuzzName(f *testing.F) {
	for _, seed := range []string{"name.txt", "../escape", "e\u0301", "\x00", "a\u202eb"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 8192 {
			return
		}
		name, err := SanitizeName(raw)
		if err != nil {
			return
		}
		again, err := SanitizeName(name)
		if err != nil || again != name || !utf8.ValidString(name) || strings.ContainsAny(name, `/\`) {
			t.Fatal("name normalization invariant")
		}
	})
}
