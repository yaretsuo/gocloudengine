package files

import (
	"encoding/base64"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

// Cursor is the position in the (created_at DESC, id DESC) keyset.
type Cursor struct {
	CreatedAt time.Time
	ID        uuid.UUID
}

func encodeCursor(c Cursor) string {
	raw := strconv.FormatInt(c.CreatedAt.UnixMicro(), 10) + ":" + c.ID.String()
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeCursor(encoded string) (Cursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return Cursor{}, apperr.Validation("invalid cursor")
	}
	ts, id, ok := strings.Cut(string(raw), ":")
	if !ok {
		return Cursor{}, apperr.Validation("invalid cursor")
	}
	micros, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return Cursor{}, apperr.Validation("invalid cursor")
	}
	fileID, err := uuid.Parse(id)
	if err != nil {
		return Cursor{}, apperr.Validation("invalid cursor")
	}
	return Cursor{CreatedAt: time.UnixMicro(micros).UTC(), ID: fileID}, nil
}

func cursorFromFile(f File) string {
	return encodeCursor(Cursor{CreatedAt: f.CreatedAt, ID: f.ID})
}
