package files

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

const (
	// Preserve old no-limit responses for every formerly listable folder.
	DefaultFolderPageSize = 1000
	MaxFolderPageSize     = 1000
	maxFolderCursorBytes  = 4096
)

// FolderCursor is a position, never an authorization capability. Its key uses
// PostgreSQL's lower()/collation, identical to the unique sibling-name index.
type FolderCursor struct {
	Version  int        `json:"v"`
	OwnerID  uuid.UUID  `json:"owner"`
	ParentID *uuid.UUID `json:"parent"`
	Name     string     `json:"name"`
}

func encodeFolderCursor(c FolderCursor) string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}
func decodeFolderCursor(value string, owner uuid.UUID, parent *uuid.UUID) (FolderCursor, error) {
	bad := apperr.Validation("invalid folder cursor")
	var c FolderCursor
	if len(value) > maxFolderCursorBytes {
		return c, bad
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil || !utf8.Valid(raw) {
		return c, bad
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&c) != nil {
		return c, bad
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return c, bad
	}
	if c.Version != 1 || c.OwnerID != owner || !(c.ParentID == nil && parent == nil || c.ParentID != nil && parent != nil && *c.ParentID == *parent) || c.Name == "" || len(c.Name) > 2048 || strings.ContainsRune(c.Name, 0) {
		return c, bad
	}
	return c, nil
}
