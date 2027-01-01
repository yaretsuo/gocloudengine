package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/config"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

func runFsck(args []string) error {
	fs := newFlagSet("fsck")
	deleteOrphans := fs.Bool("delete-orphans", false, "disabled online; use read-only fsck and confirmed-aborted cleanup")
	batch := fs.Int("batch", maintenance.DefaultFsckBatch, "metadata/reference batch size (1..1000)")
	samples := fs.Int("samples", maintenance.DefaultFsckSamples, "maximum examples per issue type (1..1000)")
	metadataOnly := fs.Bool("metadata-only", false, "skip SHA-256; verify existence and size only")
	timeout := fs.Duration("timeout", 30*time.Minute, "maximum audit duration")
	grace := fs.Duration("grace", time.Hour, "omit recent untracked objects from the report; never authorizes deletion")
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

	if *batch < 1 || *batch > 1000 || *samples < 1 || *samples > 1000 || *timeout <= 0 {
		return errors.New("invalid fsck batch/samples/timeout")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	base, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(base, *timeout)
	defer cancel()

	db, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	blobs, err := storage.OpenLocalReadOnly(cfg.StorageRoot)
	if err != nil {
		return err
	}
	defer blobs.Close()

	store, err := maintenance.NewInspectionStore(ctx, db)
	if err != nil {
		return err
	}
	inspector := maintenance.NewInspector(store, blobs, newLogger(cfg))
	options := maintenance.FsckOptions{
		DeleteOrphans: *deleteOrphans,
		Grace:         *grace,
		BatchSize:     *batch, SampleLimit: *samples, MetadataOnly: *metadataOnly,
		Progress: func(p maintenance.FsckProgress) {
			fmt.Fprintf(os.Stderr, "fsck phase=%s files=%d objects=%d problems=%d\n", p.Phase, p.Files, p.Objects, p.Problems)
		},
	}
	report, runErr := inspector.Run(ctx, options)

	printFsckReport(os.Stdout, report)
	if runErr != nil {
		return runErr
	}
	stages, err := maintenance.CheckUploadStages(ctx, db, blobs, options)
	if err != nil {
		return err
	}
	fmt.Printf("upload staging checked=%d busy_or_changed=%d problems=%d\n", stages.Checked, stages.Busy, stages.Problems)
	for _, id := range stages.ProblemIDs {
		fmt.Printf("  invalid upload staging operation_id=%s\n", id)
	}
	if stages.Problems > 0 {
		return fmt.Errorf("fsck found %d invalid upload prefixes, %d missing and %d corrupt files",
			stages.Problems, report.MissingCount, report.CorruptCount)
	}
	if report.Problems() > 0 {
		return fmt.Errorf("fsck found %d missing and %d corrupt files",
			report.MissingCount, report.CorruptCount)
	}
	return nil
}

func printFsckReport(out *os.File, report maintenance.FsckReport) {
	fmt.Fprintf(out, "checked %d objects and %d files (%d in trash)\n",
		report.Objects, report.Files, report.Trashed)
	fmt.Fprintf(out, "hashed=%d changed=%d read_errors=%d managed_objects=%d\n", report.HashedFiles, report.Changed, report.ReadErrors, report.ManagedObjects)

	fmt.Fprintf(out, "orphans: %d (%d bytes, %d within grace)\n",
		report.OrphanCount, report.OrphanBytes(), report.WithinGrace)
	printLimit(out, len(report.Orphans), func(i int) string {
		o := report.Orphans[i]
		return fmt.Sprintf("  orphan %s size=%d modified=%s",
			o.Key, o.Size, o.ModTime.UTC().Format(time.RFC3339))
	})
	if report.DeletedOrphans > 0 {
		fmt.Fprintf(out, "deleted orphans: %d (%d bytes)\n",
			report.DeletedOrphans, report.DeletedBytes)
	}

	fmt.Fprintf(out, "missing: %d (up to %d samples)\n", report.MissingCount, len(report.Missing))
	printLimit(out, len(report.Missing), func(i int) string {
		m := report.Missing[i]
		return fmt.Sprintf("  missing file_id=%s storage_key=%s", m.ID, m.StorageKey)
	})

	fmt.Fprintf(out, "corrupt: %d (up to %d samples)\n", report.CorruptCount, len(report.Corrupt))
	printLimit(out, len(report.Corrupt), func(i int) string {
		c := report.Corrupt[i]
		return fmt.Sprintf("  corrupt file_id=%s storage_key=%s reason=%q",
			c.ID, c.StorageKey, c.Reason)
	})
}

func printLimit(out *os.File, total int, line func(int) string) {
	limit := min(total, maintenance.MaxFsckSamples)
	for i := range limit {
		fmt.Fprintln(out, line(i))
	}
	if total > limit {
		fmt.Fprintf(out, "  ... and %d more\n", total-limit)
	}
}
