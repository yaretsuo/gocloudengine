package files

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
)

const maxNameRunes = 255

// Name comparisons use the same PostgreSQL case mapping as folder names.
func fileNameScope(folder *uuid.UUID) string {
	if folder == nil {
		return `owner_id=$1 AND folder_id IS NULL AND $2::uuid IS NULL AND deleted_at IS NULL`
	}
	return `owner_id=$1 AND folder_id=$2 AND deleted_at IS NULL`
}

// FileNameTaken checks the owner's active files in one directory.
func (r *PostgresRepository) FileNameTaken(ctx context.Context, owner uuid.UUID, folder *uuid.UUID, name string, except uuid.UUID) (bool, error) {
	query := `SELECT EXISTS(SELECT 1 FROM files WHERE ` + fileNameScope(folder) + ` AND lower(name)=lower($3) AND id<>$4)`
	var taken bool
	err := r.db.QueryRowContext(ctx, query, owner, nullUUID(folder), name, except).Scan(&taken)
	return taken, err
}

// availableFileName runs under the same owner lock as the subsequent insert.
// Check short batches so a run of existing suffixes needs few round trips.
func (r *PostgresRepository) availableFileName(ctx context.Context, owner uuid.UUID, folder *uuid.UUID, name string) (string, error) {
	taken, err := r.FileNameTaken(ctx, owner, folder, name, uuid.Nil)
	if err != nil || !taken {
		return name, err
	}
	stem, ext, index := splitCopyName(name)
	query := `SELECT c.candidate FROM unnest($3::text[]) WITH ORDINALITY AS c(candidate,pos)
		WHERE NOT EXISTS (SELECT 1 FROM files WHERE ` + fileNameScope(folder) + ` AND lower(name)=lower(c.candidate))
		ORDER BY c.pos LIMIT 1`
	var candidates [32]string
	for {
		for i := range candidates {
			candidates[i] = copyName(stem, ext, index)
			index++
			if index == 0 {
				index = 1
			}
		}
		err := r.db.QueryRowContext(ctx, query, owner, nullUUID(folder), candidates[:]).Scan(&name)
		if !errors.Is(err, sql.ErrNoRows) {
			return name, err
		}
	}
}

func splitCopyName(name string) (stem, ext string, index uint64) {
	stem, index = name, 1
	if dot := strings.LastIndexByte(name, '.'); dot > 0 {
		stem, ext = name[:dot], name[dot:]
	}
	if start := strings.LastIndex(stem, " ("); start > 0 && strings.HasSuffix(stem, ")") {
		digits := stem[start+2 : len(stem)-1]
		if n, err := strconv.ParseUint(digits, 10, 64); err == nil && n > 0 && digits == strconv.FormatUint(n, 10) {
			stem, index = stem[:start], max(n+1, 1)
		}
	}
	return stem, ext, index
}

func copyName(stem, ext string, index uint64) string {
	suffix := " (" + strconv.FormatUint(index, 10) + ")"
	available := maxNameRunes - len(suffix)
	extension := []rune(ext)
	// Reserve part of the stem even for unusually long extensions.
	extension = extension[:min(len(extension), available-1)]
	base := []rune(stem)
	base = base[:min(len(base), available-len(extension))]
	return strings.TrimSpace(string(base) + suffix + string(extension))
}

func fileNameConflict() error {
	return apperr.Conflict("a file with this name already exists in the destination")
}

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
