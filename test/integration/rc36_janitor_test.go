//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

func rc36Janitor(f *rc34Fixture, retention time.Duration) *maintenance.Service {
	db := f.h.db
	return maintenance.New(maintenance.NewPostgresStore(db), database.NewTransactor(db),
		f.h.store, auth.NewPostgresTokenStore(db), 7*24*time.Hour, f.h.log).
		WithAdminCleanup(f.confirmations, retention)
}

func TestRC36JanitorAuditAndConfirmationsBatches(t *testing.T) {
	f := newRC34Fixture(t)
	owner, _ := f.account(t, users.RoleAdmin, "")
	medium, recent := uuid.New(), uuid.New()
	_, err := f.admin.Exec(`INSERT INTO admin_audit(id,occurred_at,source,target_id,action)
		SELECT gen_random_uuid(),now()-interval '91 days','cli',$1::uuid,'create_user' FROM generate_series(1,1002)
		UNION ALL SELECT $2::uuid,now()-interval '2 days','cli',$1,'create_user'
		UNION ALL SELECT $3::uuid,now()-interval '30 minutes','cli',$1,'create_user'`, owner, medium, recent)
	require.NoError(t, err)
	_, err = f.admin.Exec(`INSERT INTO admin_confirmations(token_hash,admin_id,family_id,security_version,expires_at,request_hmac)
		SELECT decode(repeat(md5(i::text),2),'hex'),$1,gen_random_uuid(),1,
			now()+CASE WHEN i<=1002 THEN interval '-1 minute' ELSE interval '1 hour' END,decode(repeat('00',32),'hex')
		FROM generate_series(1,1003) i`, owner)
	require.NoError(t, err)
	// Aging alone must not release A02 reservations or let janitor delete their objects.
	opID := uuid.New()
	repo := files.NewUploadOperations(f.h.db)
	require.NoError(t, repo.CreatePendingUpload(t.Context(), owner, opID, files.UploadIntent{
		FileID: uuid.New(), StorageKey: storage.NewKey(), Name: "pending", TTL: time.Hour, ReserveBytes: 32,
	}))

	janitor := rc36Janitor(f, 0)
	for _, want := range []int64{1000, 2, 0} {
		stats, err := janitor.RunOnce(t.Context())
		require.NoError(t, err)
		require.Equal(t, want, stats.AuditEvents)
		require.Equal(t, want, stats.Confirmations)
		require.Zero(t, stats.FileAttempts)
		require.Zero(t, stats.FolderAttempts)
		require.False(t, stats.BudgetExhausted)
	}
	var remaining int
	require.NoError(t, f.admin.QueryRow(`SELECT count(*) FROM admin_audit WHERE id IN ($1,$2)`, medium, recent).Scan(&remaining))
	require.Equal(t, 2, remaining)
	stats, err := rc36Janitor(f, time.Hour).RunOnce(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, stats.AuditEvents)
	require.Zero(t, stats.Confirmations)
	var survivor uuid.UUID
	require.NoError(t, f.admin.QueryRow(`SELECT id FROM admin_audit`).Scan(&survivor))
	require.Equal(t, recent, survivor)
	var live bool
	require.NoError(t, f.admin.QueryRow(`SELECT expires_at>statement_timestamp() FROM admin_confirmations`).Scan(&live))
	require.True(t, live)
	var reserved int64
	require.NoError(t, f.admin.QueryRow(`SELECT reserved_bytes FROM upload_operations WHERE id=$1 AND state='pending'`, opID).Scan(&reserved))
	require.EqualValues(t, 32, reserved)
}

func TestRC36JanitorConfirmationCancellation(t *testing.T) {
	f := newRC34Fixture(t)
	owner, _ := f.account(t, users.RoleAdmin, "")
	_, err := f.admin.Exec(`INSERT INTO admin_confirmations(token_hash,admin_id,family_id,security_version,expires_at,request_hmac)
		VALUES(decode(repeat('01',32),'hex'),$1,gen_random_uuid(),1,now()-interval '1 minute',decode(repeat('00',32),'hex'))`, owner)
	require.NoError(t, err)
	holder, err := f.admin.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = holder.Rollback() }()
	_, err = holder.Exec(`SELECT FROM admin_confirmations FOR UPDATE`)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	janitor := rc36Janitor(f, time.Hour)
	done := make(chan error, 1)
	go func() {
		_, err := janitor.RunOnce(ctx)
		done <- err
	}()
	matchesLockWait := func(want bool) bool {
		var waiting bool
		err := f.admin.QueryRow(`SELECT EXISTS(SELECT FROM pg_stat_activity WHERE application_name=$1
			AND wait_event_type='Lock' AND query LIKE '%DELETE FROM admin_confirmations%')`, f.tag).Scan(&waiting)
		return err == nil && waiting == want
	}
	require.Eventually(t, func() bool { return matchesLockWait(true) }, 2*time.Second, 10*time.Millisecond)
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("janitor failed to honor cancellation")
	}
	// pgx returns to the caller before its asynchronous server cancel completes.
	// Keep the row locked until PostgreSQL has stopped waiting on the delete.
	require.Eventually(t, func() bool { return matchesLockWait(false) }, 2*time.Second, 10*time.Millisecond)
	require.NoError(t, holder.Rollback())
	stats, err := janitor.RunOnce(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, stats.Confirmations)
}
