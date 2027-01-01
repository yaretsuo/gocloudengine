package files

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

// Keep the normalized contract and the authenticated cursor scope identical.
type searchFilters struct {
	Query, Type, Folder, Sort, Direction                     string
	MinSize, MaxSize                                         *int64
	CreatedFrom, CreatedBefore, ModifiedFrom, ModifiedBefore *time.Time
}

var searchSort = map[string]string{
	"created":  "created_at",
	"modified": "COALESCE(modified_at,created_at)",
	"name":     "lower(name)",
	"size":     "COALESCE(size,-1)",
}

var searchInstant = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,6})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

func parseSearch(values url.Values) (searchFilters, error) {
	f := searchFilters{Sort: "created", Direction: "desc"}
	invalid := func() (searchFilters, error) {
		return searchFilters{}, apperr.Validation("invalid search parameters")
	}
	for key, entries := range values {
		if len(entries) != 1 || (entries[0] == "" && key != "q" && key != "cursor") {
			return invalid()
		}
		value := entries[0]
		switch key {
		case "limit", "cursor": // checked separately
		case "q":
			value = strings.TrimSpace(value)
			if !utf8.ValidString(value) || utf8.RuneCountInString(value) > 255 || strings.ContainsRune(value, 0) {
				return invalid()
			}
			f.Query = norm.NFC.String(value)
		case "type":
			switch value {
			case "file", "folder", "image", "audio", "video", "text", "pdf", "archive", "office", "other":
				f.Type = value
			default:
				return invalid()
			}
		case "folder_id":
			if value != "root" {
				id, err := uuid.Parse(value)
				if err != nil || len(value) != 36 || id == uuid.Nil {
					return invalid()
				}
				value = id.String()
			}
			f.Folder = value
		case "sort":
			if searchSort[value] == "" {
				return invalid()
			}
			f.Sort = value
		case "direction":
			if value != "asc" && value != "desc" {
				return invalid()
			}
			f.Direction = value
		case "min_size", "max_size":
			n, err := strconv.ParseUint(value, 10, 63)
			if err != nil {
				return invalid()
			}
			size := int64(n)
			if key == "min_size" {
				f.MinSize = &size
			} else {
				f.MaxSize = &size
			}
		case "created_from", "created_before", "modified_from", "modified_before":
			if !searchInstant.MatchString(value) {
				return invalid()
			}
			at, err := time.Parse(time.RFC3339Nano, value)
			if err != nil || at.Year() < 1 || at.UTC().Year() < 1 || at.UTC().Year() > 9999 {
				return invalid()
			}
			at = at.UTC()
			switch key {
			case "created_from":
				f.CreatedFrom = &at
			case "created_before":
				f.CreatedBefore = &at
			case "modified_from":
				f.ModifiedFrom = &at
			case "modified_before":
				f.ModifiedBefore = &at
			}
		default:
			return invalid()
		}
	}
	size := f.MinSize != nil || f.MaxSize != nil
	if (size && f.Type == "folder") || (f.MinSize != nil && f.MaxSize != nil && *f.MinSize > *f.MaxSize) ||
		(f.CreatedFrom != nil && f.CreatedBefore != nil && !f.CreatedFrom.Before(*f.CreatedBefore)) ||
		(f.ModifiedFrom != nil && f.ModifiedBefore != nil && !f.ModifiedFrom.Before(*f.ModifiedBefore)) {
		return invalid()
	}
	if f.Query == "" && f.Type == "" && f.Folder == "" && !size && f.CreatedFrom == nil && f.CreatedBefore == nil && f.ModifiedFrom == nil && f.ModifiedBefore == nil {
		return searchFilters{}, apperr.Validation("enter a filename or select a filter")
	}
	return f, nil
}

// WithSearchSecret derives a separate key shared by instances of this deployment.
func (s *Service) WithSearchSecret(secret string) *Service {
	clone := *s
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("gocloudengine/search/cursor/v1"))
	copy(clone.searchKey[:], mac.Sum(nil))
	return &clone
}

type searchPosition struct {
	ID   uuid.UUID
	Kind string
	Name string `json:",omitempty"`
	Size int64  `json:",omitempty"`
	At   int64  `json:",omitempty"`
}

func (s *Service) searchMAC(owner uuid.UUID, f searchFilters, payload []byte) []byte {
	mac := hmac.New(sha256.New, s.searchKey[:])
	mac.Write(owner[:])
	// Bound times were validated before serialization.
	_ = json.NewEncoder(mac).Encode(f)
	mac.Write(payload)
	return mac.Sum(nil)
}

func (s *Service) searchCursor(owner uuid.UUID, f searchFilters, last SearchResult) string {
	pos := searchPosition{ID: last.ID, Kind: last.Kind}
	switch f.Sort {
	case "name":
		pos.Name = last.Name
	case "size":
		pos.Size = -1
		if last.Size != nil {
			pos.Size = *last.Size
		}
	case "modified":
		pos.At = last.ModifiedAt.UnixMicro()
	default:
		pos.At = last.CreatedAt.UnixMicro()
	}
	payload, _ := json.Marshal(pos)
	return base64.RawURLEncoding.EncodeToString(append(payload, s.searchMAC(owner, f, payload)...))
}

func (s *Service) searchAfter(owner uuid.UUID, f searchFilters, raw string) (*searchPosition, error) {
	if raw == "" {
		return nil, nil
	}
	invalid := apperr.Validation("invalid search cursor")
	if len(raw) > 4096 || strings.ContainsAny(raw, "\r\n") {
		return nil, invalid
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil || len(b) <= sha256.Size {
		return nil, invalid
	}
	payload := b[:len(b)-sha256.Size]
	var pos searchPosition
	if !hmac.Equal(b[len(payload):], s.searchMAC(owner, f, payload)) || json.Unmarshal(payload, &pos) != nil {
		return nil, invalid
	}
	return &pos, nil
}
