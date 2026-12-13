package database

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

func TestMigrationCatalogValidation(t *testing.T) {
	pair := func() fstest.MapFS {
		return fstest.MapFS{
			"migrations/000002_two.up.sql":   {Data: []byte("DO $$ BEGIN PERFORM 1; END $$;")},
			"migrations/000002_two.down.sql": {Data: []byte("SELECT 2;")},
			"migrations/000010_ten.up.sql":   {Data: []byte("SELECT 10;")},
			"migrations/000010_ten.down.sql": {},
		}
	}
	tests := []struct {
		name string
		edit func(fstest.MapFS)
	}{
		{"missing_down", func(f fstest.MapFS) { delete(f, "migrations/000002_two.down.sql") }},
		{"duplicate_version", func(f fstest.MapFS) { f["migrations/2_duplicate.up.sql"] = &fstest.MapFile{} }},
		{"overflow", func(f fstest.MapFS) { f["migrations/9223372036854775808_bad.up.sql"] = &fstest.MapFile{} }},
		{"zero", func(f fstest.MapFS) { f["migrations/0_bad.up.sql"] = &fstest.MapFile{} }},
		{"bad_direction", func(f fstest.MapFS) { f["migrations/3_bad.side.sql"] = &fstest.MapFile{} }},
		{"empty", func(f fstest.MapFS) { clear(f) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := pair()
			tt.edit(f)
			_, err := migrationCatalog(f)
			require.Error(t, err)
		})
	}
	catalog, err := migrationCatalog(pair())
	require.NoError(t, err)
	require.Equal(t, int64(2), catalog[0].version)
	require.Equal(t, int64(10), catalog[1].version)
	require.Equal(t, "DO $$ BEGIN PERFORM 1; END $$;", catalog[0].up)
	_, err = migrationCatalog(migrationsFS)
	require.NoError(t, err)
}

func TestMigrationStateMachine(t *testing.T) {
	catalog := []sqlMigration{{version: 1}, {version: 2}, {version: 12}}
	tests := []struct {
		name, action string
		state        migrationState
		targets      []int64
		wantError    bool
	}{
		{"fresh_up", "up", migrationState{version: -1}, []int64{1, 2, 12}, false},
		{"latest_up", "up", migrationState{version: 12, present: true}, nil, false},
		{"one_down", "down", migrationState{version: 12, present: true}, []int64{2}, false},
		{"last_down", "down", migrationState{version: 1, present: true}, []int64{-1}, false},
		{"reset", "reset", migrationState{version: 12, present: true}, []int64{2, 1, -1}, false},
		{"empty_reset", "reset", migrationState{version: -1}, nil, false},
		{"empty_down", "down", migrationState{version: -1}, nil, true},
		{"unknown", "up", migrationState{version: 13, present: true}, nil, true},
		{"zero_row", "up", migrationState{version: 0, present: true}, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps, err := planMigrations(catalog, tt.state, tt.action)
			if tt.wantError {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			var targets []int64
			for _, step := range steps {
				targets = append(targets, step.target)
			}
			require.Equal(t, tt.targets, targets)
		})
	}
	for _, version := range []int64{-1, 1, 12} {
		state := migrationState{version: version, dirty: true, present: true}
		for _, action := range []string{"up", "down", "reset"} {
			_, err := planMigrations(catalog, state, action)
			var dirty DirtyMigrationError
			require.ErrorAs(t, err, &dirty)
			require.Equal(t, version, dirty.Version)
		}
	}
	_, err := planMigrations(catalog, migrationState{}, "down")
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestMigrationVersionSentinelAndCancellation(t *testing.T) {
	v, dirty, err := publicMigrationVersion(migrationState{version: -1, dirty: true, present: true})
	require.Zero(t, v)
	require.True(t, dirty)
	var fault DirtyMigrationError
	require.ErrorAs(t, err, &fault)
	require.Equal(t, int64(-1), fault.Version)
	v, dirty, err = publicMigrationVersion(migrationState{version: 12, dirty: true, present: true})
	require.NoError(t, err)
	require.Equal(t, uint(12), v)
	require.True(t, dirty)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, run := range []func(context.Context) error{
		func(ctx context.Context) error { return Up(ctx, nil) },
		func(ctx context.Context) error { return Down(ctx, nil) },
		func(ctx context.Context) error { return Reset(ctx, nil) },
		func(ctx context.Context) error { _, _, err := Version(ctx, nil); return err },
	} {
		require.ErrorIs(t, run(ctx), context.Canceled)
	}
}

func TestMigrationLockGoldenVectors(t *testing.T) {
	// Values captured from the former official helper before removing it.
	for _, tt := range []struct {
		database, schema string
		key              int64
	}{
		{"app_test", "public", 3950740837},
		{"gocloud_integration", "public", 2901289567},
		{"gocloud_integration", "recovery_fixture", 3289079241},
	} {
		require.Equal(t, tt.key, migrationLockKey(tt.database, tt.schema))
	}
}

func TestMigrationHistoricalCatalog(t *testing.T) {
	catalog, err := migrationCatalog(migrationsFS)
	require.NoError(t, err)
	require.Len(t, catalog, 18)
	hash := sha256.New()
	for _, file := range catalog[:12] {
		_, err := fmt.Fprintf(hash, "%s\x00%s\x00%s\x00%s\x00", file.upName, file.up, file.downName, file.down)
		require.NoError(t, err)
	}
	require.Equal(t, "b5e1467d8db8cbe0effca889f9c6de89ab762b605acd5c24a76b3bc3a710271e", fmt.Sprintf("%x", hash.Sum(nil)))
}
