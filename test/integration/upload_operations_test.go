//go:build integration

package integration

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

func operationFixture(t *testing.T, ttl time.Duration) (*files.UploadOperations, uuid.UUID, uuid.UUID, files.UploadOperation) {
	t.Helper()
	h := newHarness(t)
	u := h.createUser(t, 1<<20)
	id := uuid.New()
	r := files.NewUploadOperations(testDB)
	var op files.UploadOperation
	require.NoError(t, r.WithTx(t.Context(), u.ID, id, func(tx *files.UploadOperationTx) error {
		var err error
		op, err = tx.Create(files.UploadIntent{FileID: uuid.New(), StorageKey: storage.NewKey(), Name: "upload.txt", TTL: ttl})
		return err
	}))
	return r, u.ID, id, op
}

func operationContent() files.UploadedContent {
	sum := sha256.Sum256([]byte("payload"))
	return files.UploadedContent{Size: 7, MIME: "text/plain", SHA256: sum[:]}
}

func requireSQLState(t *testing.T, err error, code string) {
	t.Helper()
	var pgerr *pgconn.PgError
	require.ErrorAs(t, err, &pgerr)
	require.Equal(t, code, pgerr.Code)
}

func TestUploadMigrationPreservesLegacyFiles(t *testing.T) {
	// Reconstruct schema v7 with an existing file, then run the real embedded
	// migrations v8/v9. This never rolls back the suite's shared schema.
	schema := "upload_migration_" + uuid.New().String()[:8]
	_, err := testDB.Exec(`CREATE SCHEMA ` + schema)
	require.NoError(t, err)
	t.Cleanup(func() { _, err := testDB.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); require.NoError(t, err) })
	u, err := url.Parse(testDSN)
	require.NoError(t, err)
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := database.Open(t.Context(), u.String())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	paths, err := filepath.Glob("../../internal/database/migrations/*.up.sql")
	require.NoError(t, err)
	for _, path := range paths {
		if filepath.Base(path) >= "000008" {
			continue
		}
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		_, err = db.Exec(string(data))
		require.NoError(t, err)
	}
	_, err = db.Exec(`CREATE TABLE schema_migrations(version bigint PRIMARY KEY, dirty boolean NOT NULL); INSERT INTO schema_migrations VALUES (7,false)`)
	require.NoError(t, err)
	owner, file := uuid.New(), uuid.New()
	_, err = db.Exec(`INSERT INTO users(id,email,password_hash) VALUES($1,$2,'test')`, owner, owner.String()+"@example.com")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO files(id,owner_id,name,size,mime,sha256,storage_key) VALUES($1,$2,'legacy',0,'text/plain',$3,$4)`, file, owner, make([]byte, 32), storage.NewKey())
	require.NoError(t, err)
	require.NoError(t, database.Up(t.Context(), db))
	version, dirty, err := database.Version(t.Context(), db)
	require.NoError(t, err)
	require.Equal(t, uint(22), version)
	require.False(t, dirty)
	var linked uuid.NullUUID
	require.NoError(t, db.QueryRow(`SELECT upload_operation_id FROM files WHERE id=$1`, file).Scan(&linked))
	require.False(t, linked.Valid)
	// Old repository inserts still work without knowing about the new column.
	_, err = files.NewPostgresRepository(db).CreateFile(t.Context(), files.File{OwnerID: owner, Name: "old writer", MIME: "text/plain", SHA256: make([]byte, 32), StorageKey: storage.NewKey()})
	require.NoError(t, err)
	var indexes int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM pg_indexes WHERE schemaname=$1 AND indexname IN ('upload_operations_pending_idx','upload_operations_cleanup_idx','upload_operations_owner_idx')`, schema).Scan(&indexes))
	require.Equal(t, 3, indexes)
}

func TestUploadOperationSchemaConstraints(t *testing.T) {
	_, owner, id, op := operationFixture(t, time.Hour)
	for _, query := range []string{
		`UPDATE upload_operations SET state='invalid' WHERE id=$1`,
		`UPDATE upload_operations SET state='committed',completed_at=clock_timestamp() WHERE id=$1`,
		`UPDATE upload_operations SET state='aborted',completed_at=clock_timestamp() WHERE id=$1`,
		`UPDATE upload_operations SET cleanup_attempts=-1 WHERE id=$1`,
		`UPDATE upload_operations SET cleanup_failures=-1 WHERE id=$1`,
		`UPDATE upload_operations SET cleanup_failures=1 WHERE id=$1`,
		`UPDATE upload_operations SET reconcile_failures=-1 WHERE id=$1`,
		`UPDATE upload_operations SET size=-1 WHERE id=$1`,
		`UPDATE upload_operations SET sha256='bad'::bytea WHERE id=$1`,
		`UPDATE upload_operations SET mime='' WHERE id=$1`,
		`UPDATE upload_operations SET expires_at=created_at WHERE id=$1`,
		`UPDATE upload_operations SET name='different intent' WHERE id=$1`,
	} {
		_, err := testDB.Exec(query, id)
		requireSQLState(t, err, "23514")
	}
	// UNIQUE identifiers and FK restrictions protect journal retention.
	for _, keys := range []struct {
		id, file uuid.UUID
		key      string
	}{
		{id, uuid.New(), storage.NewKey()},        // operation identity
		{uuid.New(), op.FileID, storage.NewKey()}, // reserved file identity
		{uuid.New(), uuid.New(), op.StorageKey},   // reserved storage identity
	} {
		_, err := testDB.Exec(`INSERT INTO upload_operations(id,owner_id,file_id,storage_key,name,created_at,updated_at,expires_at)
			SELECT $2,owner_id,$3,$4,name,created_at,updated_at,expires_at FROM upload_operations WHERE id=$1`, id, keys.id, keys.file, keys.key)
		requireSQLState(t, err, "23505")
	}
	_, err := testDB.Exec(`INSERT INTO upload_operations(id,owner_id,file_id,storage_key,name,created_at,updated_at,expires_at)
		SELECT $2,$3,$4,$5,name,created_at,updated_at,expires_at FROM upload_operations WHERE id=$1`, id, uuid.New(), uuid.New(), uuid.New(), storage.NewKey())
	requireSQLState(t, err, "23503")
	_, err = testDB.Exec(`DELETE FROM users WHERE id=$1`, owner)
	requireSQLState(t, err, "23503")
	_, err = testDB.Exec(`INSERT INTO files(owner_id,name,size,mime,sha256,storage_key,upload_operation_id) VALUES($1,'bad FK',0,'text/plain',$2,$3,$4)`, owner, make([]byte, 32), storage.NewKey(), uuid.New())
	requireSQLState(t, err, "23503")
	// Intent also remains immutable before commitment.
	_, err = testDB.Exec(`UPDATE upload_operations SET storage_key=$2 WHERE id=$1`, id, storage.NewKey())
	requireSQLState(t, err, "23514")
	require.NotEmpty(t, op.StorageKey)
}

func TestUploadCreateRejectsLegacyIdentityCollision(t *testing.T) {
	r, owner, _, _ := operationFixture(t, time.Hour)
	legacy, err := files.NewPostgresRepository(testDB).CreateFile(t.Context(), files.File{
		OwnerID: owner, Name: "legacy", MIME: "text/plain", SHA256: make([]byte, 32), StorageKey: storage.NewKey(),
	})
	require.NoError(t, err)
	for _, intent := range []files.UploadIntent{
		{FileID: legacy.ID, StorageKey: storage.NewKey(), Name: "collision", TTL: time.Hour},
		{FileID: uuid.New(), StorageKey: legacy.StorageKey, Name: "collision", TTL: time.Hour},
	} {
		id := uuid.New()
		err := r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error { _, err := tx.Create(intent); return err })
		var ae *apperr.Error
		require.ErrorAs(t, err, &ae)
		require.Equal(t, "conflict", ae.Code)
		var n int
		require.NoError(t, testDB.QueryRow(`SELECT count(*) FROM upload_operations WHERE id=$1`, id).Scan(&n))
		require.Zero(t, n)
	}
}

func TestUploadFinalizePreservesInsertError(t *testing.T) {
	r, owner, id, _ := operationFixture(t, time.Hour)
	installUploadTestTrigger(t, "files", fmt.Sprintf(`IF NEW.upload_operation_id = '%s'::uuid THEN
		RAISE EXCEPTION 'injected insert failure' USING ERRCODE = '23514';
	END IF;`, id))
	err := r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error {
		_, err := tx.Finalize(operationContent())
		return err
	})
	requireSQLState(t, err, "23514")
	var state string
	require.NoError(t, testDB.QueryRow("SELECT state FROM upload_operations WHERE id=$1", id).Scan(&state))
	require.Equal(t, "pending", state)
}

func TestUploadOperationTransitionsRollbackTogether(t *testing.T) {
	for _, finalize := range []bool{false, true} {
		t.Run(fmt.Sprintf("finalize=%v", finalize), func(t *testing.T) {
			r, owner, id, _ := operationFixture(t, time.Hour)
			failure := errors.New("callback failed after state transition")
			err := r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error {
				if finalize {
					_, err := tx.Finalize(operationContent())
					if err != nil {
						return err
					}
				} else {
					_, err := tx.Abort("cancelled", false)
					if err != nil {
						return err
					}
				}
				return failure
			})
			require.ErrorIs(t, err, failure)
			require.NoError(t, r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error {
				op, err := tx.Lock()
				require.Equal(t, files.UploadPending, op.State)
				return err
			}))
			var n int
			require.NoError(t, testDB.QueryRow(`SELECT count(*) FROM files WHERE upload_operation_id=$1`, id).Scan(&n))
			require.Zero(t, n)
		})
	}
}

func TestUploadOperationLifecycleAndNoResurrection(t *testing.T) {
	r, owner, id, op := operationFixture(t, time.Hour)
	var first files.File
	require.NoError(t, r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error {
		locked, err := tx.Lock()
		require.NoError(t, err)
		require.Equal(t, files.UploadPending, locked.State)
		require.False(t, locked.Expired)
		first, err = tx.Finalize(operationContent())
		return err
	}))
	require.Equal(t, op.FileID, first.ID)
	require.Equal(t, op.StorageKey, first.StorageKey)
	require.NoError(t, r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error {
		f, err := tx.Finalize(operationContent())
		require.Equal(t, first.ID, f.ID)
		return err
	}))
	err := r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error { _, err := tx.Abort("cancelled", false); return err })
	require.ErrorIs(t, err, files.ErrUploadTerminal)
	_, err = testDB.Exec(`UPDATE upload_operations SET state='pending',completed_at=NULL,size=NULL,mime=NULL,sha256=NULL WHERE id=$1`, id)
	requireSQLState(t, err, "23514")
	_, err = testDB.Exec(`DELETE FROM upload_operations WHERE id=$1`, id)
	requireSQLState(t, err, "23503")
	_, err = testDB.Exec(`INSERT INTO files(owner_id,name,size,mime,sha256,storage_key,upload_operation_id) VALUES($1,'duplicate',0,'text/plain',$2,$3,$4)`, owner, make([]byte, 32), storage.NewKey(), id)
	requireSQLState(t, err, "23505")
	for _, remove := range []string{`UPDATE files SET deleted_at=clock_timestamp() WHERE id=$1`, `DELETE FROM files WHERE id=$1`} {
		_, err = testDB.Exec(remove, first.ID)
		require.NoError(t, err)
		err = r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error { _, err := tx.Finalize(operationContent()); return err })
		require.True(t, apperr.IsNotFound(err), "replay must not resurrect a deleted file: %v", err)
	}
	var n int
	require.NoError(t, testDB.QueryRow(`SELECT count(*) FROM files WHERE upload_operation_id=$1`, id).Scan(&n))
	require.Zero(t, n)
}

func TestUploadOperationAbortAndOwnerIsolation(t *testing.T) {
	r, owner, id, _ := operationFixture(t, time.Hour)
	err := r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error { _, err := tx.Abort("expired", true); return err })
	require.ErrorIs(t, err, files.ErrUploadNotExpired)
	for range 2 {
		require.NoError(t, r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error {
			op, err := tx.Abort("cancelled", false)
			require.Equal(t, files.UploadAborted, op.State)
			return err
		}))
	}
	err = r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error { _, err := tx.Finalize(operationContent()); return err })
	require.ErrorIs(t, err, files.ErrUploadTerminal)
	_, err = testDB.Exec(`UPDATE upload_operations SET state='pending',completed_at=NULL,failure_code=NULL,cleanup_next_at=NULL WHERE id=$1`, id)
	requireSQLState(t, err, "23514")
	_, other, _, _ := operationFixture(t, time.Hour)
	err = r.WithTx(t.Context(), other, id, func(tx *files.UploadOperationTx) error { _, err := tx.Lock(); return err })
	require.True(t, apperr.IsNotFound(err))
}

func TestUploadConcurrentFinalize(t *testing.T) {
	r, owner, id, op := operationFixture(t, time.Hour)
	start := make(chan struct{})
	type result struct {
		file files.File
		err  error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			var f files.File
			err := r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error {
				var err error
				f, err = tx.Finalize(operationContent())
				return err
			})
			results <- result{f, err}
		}()
	}
	close(start)
	for range 2 {
		got := <-results
		require.NoError(t, got.err)
		require.Equal(t, op.FileID, got.file.ID)
	}
	var n int
	require.NoError(t, testDB.QueryRow(`SELECT count(*) FROM files WHERE upload_operation_id=$1`, id).Scan(&n))
	require.Equal(t, 1, n)
}

// waitBlocked observes actual PostgreSQL lock contention, not a guessed sleep.
func waitBlocked(t *testing.T, holderPID int, pattern string) {
	t.Helper()
	require.Eventually(t, func() bool {
		var n int
		err := testDB.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND query LIKE $1 AND $2=ANY(pg_blocking_pids(pid))`, pattern, holderPID).Scan(&n)
		return err == nil && n > 0
	}, 5*time.Second, 10*time.Millisecond)
}

func TestUploadLockOrderAndReadCommitted(t *testing.T) {
	r, owner, id, _ := operationFixture(t, time.Hour)
	blocker, err := testDB.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer blocker.Rollback()
	var pid int
	require.NoError(t, blocker.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid))
	_, err = blocker.Exec(`SELECT id FROM upload_operations WHERE id=$1 FOR UPDATE`, id)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		done <- r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error { _, err := tx.Lock(); return err })
	}()
	waitBlocked(t, pid, "SELECT id, owner_id, file_id%")
	// While blocked on upload_operations, the protocol already owns users.
	probe, err := testDB.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	_, err = probe.Exec(`SELECT id FROM users WHERE id=$1 FOR UPDATE NOWAIT`, owner)
	requireSQLState(t, err, "55P03")
	require.NoError(t, probe.Rollback())
	// Force a non-default isolation on a dedicated pool; WithTx must override it.
	u, err := url.Parse(testDSN)
	require.NoError(t, err)
	q := u.Query()
	q.Set("default_transaction_isolation", "serializable")
	u.RawQuery = q.Encode()
	db, err := sql.Open("pgx", u.String())
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, blocker.Commit())
	require.NoError(t, <-done)
	installUploadTestTrigger(t, "upload_operations", fmt.Sprintf(`
		IF NEW.owner_id = '%s'::uuid AND current_setting('transaction_isolation') <> 'read committed' THEN
			RAISE EXCEPTION 'incorrect isolation';
		END IF;`, owner))
	err = files.NewUploadOperations(db).WithTx(t.Context(), owner, uuid.New(), func(tx *files.UploadOperationTx) error {
		_, err := tx.Create(files.UploadIntent{FileID: uuid.New(), StorageKey: storage.NewKey(), Name: "isolation", TTL: time.Hour})
		return err
	})
	require.NoError(t, err)
}

// Generated identifiers and UUIDs are test-owned, never external SQL input.
func installUploadTestTrigger(t *testing.T, table, body string) {
	t.Helper()
	name := "test_upload_" + uuid.New().String()[:8]
	_, err := testDB.Exec(`CREATE FUNCTION ` + name + `() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN ` + body + ` RETURN NEW; END; $$`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := testDB.Exec(`DROP TRIGGER IF EXISTS ` + name + ` ON ` + table + `; DROP FUNCTION ` + name + `()`)
		require.NoError(t, err)
	})
	_, err = testDB.Exec(`CREATE TRIGGER ` + name + ` BEFORE INSERT ON ` + table + ` FOR EACH ROW EXECUTE FUNCTION ` + name + `()`)
	require.NoError(t, err)
}

func TestUploadExpiryAtConditionalUpdateRollsBackInsert(t *testing.T) {
	r, owner, id, op := operationFixture(t, 3*time.Second)
	const advisoryKey = 209025
	holder, err := testDB.Conn(t.Context())
	require.NoError(t, err)
	defer holder.Close()
	_, err = holder.ExecContext(t.Context(), `SELECT pg_advisory_lock($1)`, advisoryKey)
	require.NoError(t, err)
	defer holder.ExecContext(t.Context(), `SELECT pg_advisory_unlock($1)`, advisoryKey)
	var pid int
	require.NoError(t, holder.QueryRowContext(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid))
	installUploadTestTrigger(t, "files", fmt.Sprintf(`IF NEW.upload_operation_id = '%s'::uuid THEN PERFORM pg_advisory_xact_lock(%d); END IF;`, id, advisoryKey))
	done := make(chan error, 1)
	go func() {
		done <- r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error {
			// Deliberately ignore the failure: the protocol must still roll back.
			_, _ = tx.Finalize(operationContent())
			return nil
		})
	}()
	waitBlocked(t, pid, "INSERT INTO files%")
	require.Eventually(t, func() bool {
		var expired bool
		err := testDB.QueryRow(`SELECT clock_timestamp() >= $1`, op.ExpiresAt).Scan(&expired)
		return err == nil && expired
	}, 5*time.Second, 10*time.Millisecond)
	_, err = holder.ExecContext(t.Context(), `SELECT pg_advisory_unlock($1)`, advisoryKey)
	require.NoError(t, err)
	require.ErrorIs(t, <-done, files.ErrUploadExpired)
	var n int
	require.NoError(t, testDB.QueryRow(`SELECT count(*) FROM files WHERE upload_operation_id=$1`, id).Scan(&n))
	require.Zero(t, n)
	require.NoError(t, r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error {
		locked, err := tx.Lock()
		require.Equal(t, files.UploadPending, locked.State)
		return err
	}))
}

func TestUploadExpiryAfterOwnerLockWait(t *testing.T) {
	for _, abort := range []bool{false, true} {
		t.Run(fmt.Sprintf("abort=%v", abort), func(t *testing.T) {
			r, owner, id, op := operationFixture(t, 3*time.Second)
			holder, err := testDB.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer holder.Rollback()
			var pid int
			require.NoError(t, holder.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid))
			_, err = holder.Exec(`SELECT id FROM users WHERE id=$1 FOR UPDATE`, owner)
			require.NoError(t, err)
			done := make(chan error, 1)
			go func() {
				done <- r.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error {
					if abort {
						_, err := tx.Abort("expired", true)
						return err
					}
					_, err := tx.Finalize(operationContent())
					return err
				})
			}()
			waitBlocked(t, pid, "SELECT quota_bytes FROM users%")
			var startedBefore bool
			require.NoError(t, testDB.QueryRow(`SELECT xact_start < $2 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)) AND query LIKE 'SELECT quota_bytes FROM users%'`, pid, op.ExpiresAt).Scan(&startedBefore))
			require.True(t, startedBefore)
			require.Eventually(t, func() bool {
				var expired bool
				err := testDB.QueryRow(`SELECT clock_timestamp() >= $1`, op.ExpiresAt).Scan(&expired)
				return err == nil && expired
			}, 5*time.Second, 10*time.Millisecond)
			require.NoError(t, holder.Commit())
			err = <-done
			if abort {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, files.ErrUploadExpired)
			}
			var n int
			require.NoError(t, testDB.QueryRow(`SELECT count(*) FROM files WHERE upload_operation_id=$1`, id).Scan(&n))
			require.Zero(t, n)
		})
	}
}
