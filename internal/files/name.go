package files

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

const maxNameRunes = 255

// SanitizeName normalizes and validates a user-visible file or folder name.
//
// Names are never used to build filesystem paths, but rejecting separators,
// control characters and bidi overrides keeps the API predictable and prevents
// consumers from accidentally treating a name as a path.
func SanitizeName(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", apperr.Validation("name must be valid UTF-8")
	}
	name := norm.NFC.String(strings.TrimSpace(raw))
	switch {
	case name == "":
		return "", apperr.Validation("name must not be empty")
	case name == "." || name == "..":
		return "", apperr.Validation("name must not be a path component")
	case utf8.RuneCountInString(name) > maxNameRunes:
		return "", apperr.Validation(fmt.Sprintf("name must be at most %d characters", maxNameRunes))
	case strings.ContainsAny(name, `/\`):
		return "", apperr.Validation("name must not contain path separators")
	case strings.HasSuffix(name, "."):
		return "", apperr.Validation("name must not end with a dot")
	}

	for _, r := range name {
		if isUnsafeRune(r) {
			return "", apperr.Validation("name contains control or bidirectional characters")
		}
	}
	return name, nil
}

func isUnsafeRune(r rune) bool {
	switch {
	case r == 0, r < 0x20, r == 0x7f:
		return true
	case r >= 0x202a && r <= 0x202e: // bidi embedding/override
		return true
	case r >= 0x2066 && r <= 0x2069: // bidi isolates
		return true
	case r == 0x200e || r == 0x200f: // LRM / RLM
		return true
	}
	return false
}
