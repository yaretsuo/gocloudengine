package downloads

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
)

const (
	maxRoots   = 100
	maxEntries = 512
	maxFiles   = 128
	maxDepth   = 32
	maxPath    = 1024
	maxNames   = 1 << 20
	maxBytes   = 64 << 30
)

type root struct {
	Kind string
	ID   uuid.UUID
}

type archiveSpec struct {
	roots       []root
	fingerprint [32]byte
}

type node struct {
	root
	Parent    uuid.NullUUID
	Name, Key string
	Size      int64
	Digest    []byte
}

type entry struct {
	node
	Path   string
	reader io.ReadCloser
}

type manifest struct {
	entries []*entry
	size    int64
	files   int
}

func (m *manifest) close() {
	for _, e := range m.entries {
		if e.reader != nil {
			_ = e.reader.Close()
			e.reader = nil
		}
	}
}

func limitError() error {
	return apperr.New(413, "archive_limit", "Archive exceeds selection, size or path limits. Download smaller groups.")
}

func unsafePath() error {
	return apperr.New(409, "archive_path", "Unsafe or ambiguous archive name. Rename the affected items or download separately.")
}

func integrityError() error {
	return apperr.New(409, "archive_integrity", "Archive content is unavailable or inconsistent.")
}

// Reject ambiguous names instead of silently rewriting stored display names.
func validComponent(s string) bool {
	if s == "" || !utf8.ValidString(s) || strings.ContainsAny(s, `/\:*?"<>|`) ||
		strings.HasSuffix(s, ".") || strings.HasSuffix(s, " ") ||
		strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return false
	}
	base, _, _ := strings.Cut(s, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$", "CLOCK$":
		return false
	}
	if strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT") {
		device := base[3:]
		if utf8.RuneCountInString(device) == 1 && strings.Contains("0123456789¹²³", device) {
			return false
		}
	}
	return true
}

func fold(s string) string { return norm.NFC.String(cases.Fold().String(norm.NFC.String(s))) }

// Each frontier is expanded once. A selected descendant can be encountered
// again through its parent, but its children are queried only once.
const rootsSQL = `
SELECT 'folder',id,parent_id,name,''::text,0::bigint,NULL::bytea FROM folders
 WHERE owner_id=$1 AND deleted_at IS NULL AND id=ANY($2::uuid[])
UNION ALL
SELECT 'file',id,folder_id,name,storage_key,size,sha256 FROM files
 WHERE owner_id=$1 AND deleted_at IS NULL AND id=ANY($3::uuid[])`

const childrenSQL = `
(SELECT 'folder',id,parent_id,name,''::text,0::bigint,NULL::bytea FROM folders
 WHERE owner_id=$1 AND deleted_at IS NULL AND parent_id=ANY($2::uuid[]) LIMIT $3)
UNION ALL
(SELECT 'file',id,folder_id,name,storage_key,size,sha256 FROM files
 WHERE owner_id=$1 AND deleted_at IS NULL AND folder_id=ANY($2::uuid[]) LIMIT $3)
LIMIT $3`

func readTree(ctx context.Context, q database.Querier, owner uuid.UUID, roots []root) (map[root]node, error) {
	var folders, ids []uuid.UUID
	for _, r := range roots {
		if r.Kind == "folder" {
			folders = append(folders, r.ID)
		} else {
			ids = append(ids, r.ID)
		}
	}
	nodes := make(map[root]node)
	var next []uuid.UUID
	filesCount := 0
	read := func(query string, args ...any) error {
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var n node
			if err := rows.Scan(&n.Kind, &n.ID, &n.Parent, &n.Name, &n.Key, &n.Size, &n.Digest); err != nil {
				return err
			}
			if _, known := nodes[n.root]; known {
				continue
			}
			if len(nodes) >= maxEntries {
				return limitError()
			}
			nodes[n.root] = n
			if n.Kind == "folder" {
				next = append(next, n.ID)
			} else {
				filesCount++
			}
		}
		return rows.Err()
	}
	if err := read(rootsSQL, owner, folders, ids); err != nil {
		return nil, err
	}
	if len(nodes) != len(roots) {
		return nil, apperr.NotFound("archive item unavailable")
	}
	for level := 1; len(next) > 0; level++ {
		if level > maxDepth {
			return nil, limitError()
		}
		frontier := next
		next = nil
		// At most len(roots) previously seen children can overlap a frontier.
		if err := read(childrenSQL, owner, frontier, maxEntries-len(nodes)+len(roots)+1); err != nil {
			return nil, err
		}
		if filesCount > maxFiles {
			return nil, limitError()
		}
	}
	return nodes, nil
}

func makeManifest(nodes map[root]node) (*manifest, [32]byte, error) {
	var fingerprint [32]byte
	m := &manifest{}
	var top []node
	children := map[uuid.UUID][]node{}
	for _, n := range nodes {
		if !validComponent(n.Name) {
			return nil, fingerprint, unsafePath()
		}
		if _, ok := nodes[root{"folder", n.Parent.UUID}]; ok && n.Parent.Valid {
			children[n.Parent.UUID] = append(children[n.Parent.UUID], n)
		} else {
			top = append(top, n)
		}
	}
	names := 0
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	var walk func([]node, string, int) error
	walk = func(group []node, prefix string, depth int) error {
		if len(group) == 0 {
			return nil
		}
		if depth > maxDepth {
			return limitError()
		}
		slices.SortFunc(group, func(a, b node) int {
			if c := cmp.Compare(a.Kind, b.Kind); c != 0 {
				return c
			}
			return bytes.Compare(a.ID[:], b.ID[:])
		})
		seen := map[string]bool{}
		for _, n := range group {
			name := n.Name
			for suffix := 2; seen[fold(name)]; suffix++ {
				if depth != 1 {
					return unsafePath()
				}
				ext := ""
				if n.Kind == "file" {
					ext = path.Ext(n.Name)
					if ext == n.Name {
						ext = ""
					}
				}
				name = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(n.Name, ext), suffix, ext)
			}
			seen[fold(name)] = true
			e := &entry{node: n, Path: prefix + name}
			if n.Kind == "folder" {
				e.Path += "/"
			} else {
				if n.Size < 0 || len(n.Digest) != sha256.Size {
					return integrityError()
				}
				if n.Size > maxBytes-m.size || m.files >= maxFiles {
					return limitError()
				}
				m.size += n.Size
				m.files++
			}
			names += len(n.Name) + len(e.Path)
			if len(e.Path) > maxPath || names > maxNames || len(m.entries) >= maxEntries {
				return limitError()
			}
			m.entries = append(m.entries, e)
			if err := encoder.Encode(e); err != nil {
				return err
			}
			if n.Kind == "folder" {
				if err := walk(children[n.ID], e.Path, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(top, "", 1); err != nil {
		return nil, fingerprint, err
	}
	// A cycle has no top-level ancestor. Never silently omit those nodes.
	if len(m.entries) != len(nodes) {
		return nil, fingerprint, integrityError()
	}
	copy(fingerprint[:], hash.Sum(nil))
	return m, fingerprint, nil
}

// Issue only hashes metadata. Redeem pins immutable inodes in the very
// transaction that rechecks membership. COMMIT failure closes all handles.
func (h *Handler) snapshot(ctx context.Context, owner uuid.UUID, spec *archiveSpec, open bool) (*manifest, error) {
	var m *manifest
	success := false
	defer func() {
		if !success && m != nil {
			m.close()
		}
	}()
	err := h.tx.WithTx(ctx, func(ctx context.Context, q database.Querier) error {
		if _, err := q.ExecContext(ctx, "SET TRANSACTION ISOLATION LEVEL READ COMMITTED"); err != nil {
			return err
		}
		if err := files.NewPostgresRepository(q).LockOwner(ctx, owner); err != nil {
			return err
		}
		nodes, err := readTree(ctx, q, owner, spec.roots)
		if err != nil {
			return err
		}
		var digest [32]byte
		m, digest, err = makeManifest(nodes)
		if err != nil {
			return err
		}
		if !open {
			spec.fingerprint = digest
			return nil
		}
		if digest != spec.fingerprint {
			return apperr.New(409, "archive_changed", "Selection changed. Request a new download.")
		}
		for _, e := range m.entries {
			if e.Kind != "file" {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			var size int64
			e.reader, size, err = h.storage.Open(ctx, e.Key)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil || e.reader == nil || size != e.Size {
				return integrityError()
			}
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	success = true
	return m, nil
}
