package database

import (
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
)

type sqlMigration struct {
	version                    int64
	up, down, upName, downName string
}

var migrationFilename = regexp.MustCompile(`^([0-9]+)_(.+)\.(up|down)\.sql$`)

// Validate the whole catalog before opening a session or writing dirty state.
// SQL is opaque: dollar quotes and semicolons are never parsed or rewritten.
func migrationCatalog(source fs.FS) ([]sqlMigration, error) {
	entries, err := fs.ReadDir(source, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read migration catalog: %w", err)
	}
	versions := make(map[int64]*sqlMigration)
	for _, entry := range entries {
		parts := migrationFilename.FindStringSubmatch(entry.Name())
		if entry.IsDir() || parts == nil {
			return nil, fmt.Errorf("invalid migration filename %q", entry.Name())
		}
		version, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || version <= 0 {
			return nil, fmt.Errorf("invalid migration version in %q", entry.Name())
		}
		body, err := fs.ReadFile(source, "migrations/"+entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", entry.Name(), err)
		}
		file := versions[version]
		if file == nil {
			file = &sqlMigration{version: version}
			versions[version] = file
		}
		if parts[3] == "up" {
			if file.upName != "" {
				return nil, fmt.Errorf("duplicate up migration %d", version)
			}
			file.up, file.upName = string(body), entry.Name()
		} else {
			if file.downName != "" {
				return nil, fmt.Errorf("duplicate down migration %d", version)
			}
			file.down, file.downName = string(body), entry.Name()
		}
	}
	catalog := make([]sqlMigration, 0, len(versions))
	for _, file := range versions {
		if file.upName == "" || file.downName == "" {
			return nil, fmt.Errorf("migration %d requires up/down pair", file.version)
		}
		catalog = append(catalog, *file)
	}
	if len(catalog) == 0 {
		return nil, fmt.Errorf("empty migration catalog")
	}
	sort.Slice(catalog, func(i, j int) bool { return catalog[i].version < catalog[j].version })
	return catalog, nil
}
