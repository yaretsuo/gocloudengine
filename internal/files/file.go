package files

import (
	"io"
	"time"

	"github.com/google/uuid"
)

// File is persisted metadata. The bytes live in storage under StorageKey; Name
// is display-only and never used as a filesystem path.
type File struct {
	VersionID  uuid.UUID
	Generation int64
	Starred    bool
	ID         uuid.UUID
	OwnerID    uuid.UUID
	FolderID   *uuid.UUID
	Name       string
	Size       int64
	MIME       string
	SHA256     []byte
	StorageKey string
	CreatedAt  time.Time
	DeletedAt  *time.Time
}

// Download bundles metadata with an open, seekable object. The caller owns Body
// and must close it.
type Download struct {
	File File
	Body io.ReadSeekCloser
	Size int64
}

// Folder is a node of the owner's folder tree.
type Folder struct {
	Starred   bool
	sortName  string // PostgreSQL lower(name), never recomputed using Go case folding.
	ID        uuid.UUID
	OwnerID   uuid.UUID
	ParentID  *uuid.UUID
	Name      string
	CreatedAt time.Time
	DeletedAt *time.Time
}

// Page is a keyset-paginated list of files.
type Page struct {
	Items      []File
	NextCursor string
}

// FolderPage contains one bounded page of an owner's direct children.
type FolderPage struct {
	Items      []Folder
	NextCursor string
}
