package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/config"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

const fsckPrintLimit = 100

func runFsck(args []string) error {
	fs := newFlagSet("fsck")
	deleteOrphans := fs.Bool("delete-orphans", false, "disabled online; use read-only fsck and confirmed-aborted cleanup")
	grace := fs.Duration("grace", time.Hour, "protect objects newer than this (in-flight uploads)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("fsck: unexpected arguments: %v", fs.Args())
	}
	if *deleteOrphans {
		return maintenance.ErrDestructiveFsckDisabled
	}
	if *grace < 0 {
		return errors.New("--grace must not be negative")
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	db, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	blobs, err := storage.NewLocal(cfg.StorageRoot)
	if err != nil {
		return err
	}
	defer blobs.Close()

	inspector := maintenance.NewInspector(maintenance.NewPostgresStore(db), blobs, newLogger(cfg))
	report, runErr := inspector.Run(ctx, maintenance.FsckOptions{
		DeleteOrphans: *deleteOrphans,
		Grace:         *grace,
	})

	printFsckReport(os.Stdout, report)
	if runErr != nil {
		return runErr
	}
	if report.Problems() > 0 {
		return fmt.Errorf("fsck found %d missing and %d corrupt files",
			len(report.Missing), len(report.Corrupt))
	}
	return nil
}

func printFsckReport(out *os.File, report maintenance.FsckReport) {
	fmt.Fprintf(out, "checked %d objects and %d files (%d in trash)\n",
		report.Objects, report.Files, report.Trashed)

	fmt.Fprintf(out, "orphans: %d (%d bytes, %d within grace)\n",
		len(report.Orphans), report.OrphanBytes(), report.WithinGrace)
	printLimit(out, len(report.Orphans), func(i int) string {
		o := report.Orphans[i]
		return fmt.Sprintf("  orphan %s size=%d modified=%s",
			o.Key, o.Size, o.ModTime.UTC().Format(time.RFC3339))
	})
	if report.DeletedOrphans > 0 {
		fmt.Fprintf(out, "deleted orphans: %d (%d bytes)\n",
			report.DeletedOrphans, report.DeletedBytes)
	}

	fmt.Fprintf(out, "missing: %d\n", len(report.Missing))
	printLimit(out, len(report.Missing), func(i int) string {
		m := report.Missing[i]
		return fmt.Sprintf("  missing file_id=%s storage_key=%s", m.ID, m.StorageKey)
	})

	fmt.Fprintf(out, "corrupt: %d\n", len(report.Corrupt))
	printLimit(out, len(report.Corrupt), func(i int) string {
		c := report.Corrupt[i]
		return fmt.Sprintf("  corrupt file_id=%s storage_key=%s reason=%q",
			c.ID, c.StorageKey, c.Reason)
	})
}

func printLimit(out *os.File, total int, line func(int) string) {
	limit := min(total, fsckPrintLimit)
	for i := range limit {
		fmt.Fprintln(out, line(i))
	}
	if total > limit {
		fmt.Fprintf(out, "  ... and %d more\n", total-limit)
	}
}
