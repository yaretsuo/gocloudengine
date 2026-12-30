//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpapi"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

func deleteOp(target uuid.UUID) rc34Operation {
	return rc34Operation{Action: administration.ActionDeleteUser, TargetID: target, Values: json.RawMessage(`{}`)}
}
func admitDeletion(t *testing.T, f *rc34Fixture, access string, actor httpx.SessionIdentity, target uuid.UUID) {
	t.Helper()
	token := rc35Issue(t, f, actor, deleteOp(target))
	rc35Send(f.h, rc35Request(t, f.h, "DELETE", rc35Users+"/"+target.String(), access, token, `{}`)).check(t, 204, "")
}
func deletionJanitor(f *rc34Fixture) *maintenance.Service {
	return maintenance.New(maintenance.NewPostgresStore(f.h.db), database.NewTransactor(f.h.db), f.h.store, nil, time.Hour, f.h.log).
		WithAccountDeletion(f.h.db, files.NewUploadOperations(f.h.db), f.h.store)
}
func deletionDue(t *testing.T, f *rc34Fixture, target uuid.UUID) {
	t.Helper()
	_, err := f.admin.Exec(`UPDATE users SET deletion_next_at=clock_timestamp() WHERE id=$1 AND deleted_at IS NULL`, target)
	require.NoError(t, err)
}
func deletionCompleted(t *testing.T, f *rc34Fixture, target uuid.UUID) bool {
	t.Helper()
	var done bool
	require.NoError(t, f.admin.QueryRow(`SELECT deleted_at IS NOT NULL AND email IS NULL FROM users WHERE id=$1`, target).Scan(&done))
	return done
}
func drainDeletion(t *testing.T, f *rc34Fixture, target uuid.UUID) {
	t.Helper()
	// Reconstructing the worker on each pass exercises persistent progress.
	for i := 0; i < 20 && !deletionCompleted(t, f, target); i++ {
		deletionDue(t, f, target)
		_, err := deletionJanitor(f).RunOnce(t.Context())
		require.NoError(t, err)
	}
	require.True(t, deletionCompleted(t, f, target))
}
func deletionIntent() files.UploadIntent {
	return files.UploadIntent{FileID: uuid.New(), StorageKey: storage.NewKey(), Name: "deletion-test.bin", TTL: time.Hour, ReserveBytes: 8}
}

func TestAccountDeletionCleanupAndIdentityReuse(t *testing.T) {
	f := newRC34Fixture(t)
	adminID, adminEmail := f.account(t, users.RoleAdmin, b4Secret)
	adminAccess, actor := f.login(t, adminEmail, b4Secret)
	target, email := f.account(t, users.RoleUser, "")
	targetAccess, _ := f.login(t, email, "")
	credential := issueKey(t, f.h, targetAccess, 15)
	self := rc35Issue(t, f, actor, deleteOp(adminID))
	rc35Send(f.h, rc35Request(t, f.h, "DELETE", rc35Users+"/"+adminID.String(), adminAccess, self, `{}`)).check(t, 409, "")
	status, body := f.h.json(t, "POST", "/api/v1/folders", targetAccess, map[string]string{"name": "folder"})
	require.Equal(t, 201, status, string(body))
	folder := decodeJSON[folderJSON](t, body)
	status, body = f.h.upload(t, targetAccess, "public.txt", []byte("public"), folder.ID.String())
	require.Equal(t, 201, status, string(body))
	public := decodeJSON[fileJSON](t, body)
	path := "/api/v1/files/" + public.ID.String()
	status, body = f.h.json(t, "POST", path+"/shares", targetAccess, nil)
	require.Equal(t, 201, status, string(body))
	share := "/s/" + decodeJSON[map[string]any](t, body)["token"].(string)
	require.Equal(t, 200, f.h.call(t, "GET", share, "", nil, "").Status)
	ticket := rc32MintTicket(t, f.h, path, targetAccess)
	status, body = f.h.upload(t, targetAccess, "trash.txt", []byte("trash"), "")
	require.Equal(t, 201, status, string(body))
	trash := decodeJSON[fileJSON](t, body)
	status, _ = f.h.json(t, "DELETE", "/api/v1/files/"+trash.ID.String(), targetAccess, nil)
	require.Equal(t, 204, status)
	journal := files.NewUploadOperations(f.h.db)
	pending, intent := uuid.New(), deletionIntent()
	require.NoError(t, journal.CreatePendingUpload(t.Context(), target, pending, intent))
	identity := storage.UploadIdentity{OperationID: pending, Key: intent.StorageKey}
	unlock, err := f.h.store.LockUpload(pending, false)
	require.NoError(t, err)
	defer func() { unlock() }()
	// An already admitted writer has the filesystem lock before deletion.
	_, err = journal.ConfirmPendingUpload(t.Context(), target, pending)
	require.NoError(t, err)
	admitDeletion(t, f, adminAccess, actor, target)
	versionCall(t, f.h, credential.Key, "GET", path+"/content", nil, 401)
	var keys int
	require.NoError(t, f.h.db.QueryRow("SELECT count(*) FROM personal_api_keys WHERE owner_id=$1", target).Scan(&keys))
	require.Zero(t, keys)
	require.Equal(t, 401, f.h.call(t, "GET", path+"/content", targetAccess, nil, "").Status)
	require.Equal(t, 404, f.h.call(t, "GET", share, "", nil, "").Status)
	require.Equal(t, 404, f.h.call(t, "HEAD", ticket, "", nil, "").Status)
	_, err = f.auth.Login(t.Context(), email, testPassword, "", "")
	require.Error(t, err)
	_, err = f.h.db.Exec(`DELETE FROM users WHERE id=$1`, target)
	requireSQLState(t, err, "42501")
	_, err = f.admin.Exec(`UPDATE users SET blocked_at=NULL WHERE id=$1`, target)
	requireSQLState(t, err, "23514")
	_, err = f.admin.Exec(`UPDATE users SET email=NULL,deleted_at=clock_timestamp(),quota_bytes=0,deletion_next_at=NULL WHERE id=$1`, target)
	requireSQLState(t, err, "23514")
	_, err = deletionJanitor(f).RunOnce(t.Context())
	require.Error(t, err)
	require.False(t, deletionCompleted(t, f, target))
	var state, code string
	require.NoError(t, f.admin.QueryRow(`SELECT state FROM upload_operations WHERE id=$1`, pending).Scan(&state))
	require.Equal(t, "aborted", state)
	require.NoError(t, f.admin.QueryRow(`SELECT deletion_error_code FROM users WHERE id=$1`, target).Scan(&code))
	require.Equal(t, "upload_cleanup", code)
	// The first cleanup could not obtain the operation lock. The in-flight
	// writer publishes late, but neither T2 nor a new writer can be admitted.
	_, err = f.h.store.PutUpload(t.Context(), identity, strings.NewReader("late"))
	require.NoError(t, err)
	unlock()
	unlock = func() {}
	_, err = journal.ConfirmPendingUpload(t.Context(), target, pending)
	require.Error(t, err)
	require.Error(t, journal.CreatePendingUpload(t.Context(), target, uuid.New(), deletionIntent()))
	admitDeletion(t, f, adminAccess, actor, target)
	require.Equal(t, 1, rc33AuditCount(t, f.admin, "delete_user"))
	drainDeletion(t, f, target)
	admitDeletion(t, f, adminAccess, actor, target)
	require.Equal(t, 1, rc33AuditCount(t, f.admin, "delete_user"))
	require.NoError(t, f.h.store.VerifyAccountUploadCleanup(t.Context(), identity))
	var count, confirmed int
	require.NoError(t, f.admin.QueryRow(`SELECT count(*),count(*) FILTER(WHERE account_cleanup_confirmed) FROM upload_operations WHERE owner_id=$1`, target).Scan(&count, &confirmed))
	require.Equal(t, 3, count)
	require.Equal(t, 3, confirmed)
	require.NoError(t, f.admin.QueryRow(`SELECT count(*) FROM files WHERE owner_id=$1`, target).Scan(&count))
	require.Zero(t, count)
	report, err := maintenance.NewInspector(maintenance.NewPostgresStore(f.h.db), f.h.store, f.h.log).Run(t.Context(), maintenance.FsckOptions{})
	require.NoError(t, err)
	require.Zero(t, report.Problems())
	require.Zero(t, report.OrphanCount)
	require.Zero(t, report.Objects)
	r := rc36Read(t, f.h, "users/"+target.String(), adminAccess, 200)
	require.Nil(t, decodeJSON[map[string]any](t, r.Body)["email"])
	r = rc36Read(t, f.h, "users", adminAccess, 200)
	require.NotContains(t, string(r.Body), target.String())
	replacement, err := users.NewPostgresStore(f.h.db).CreateAccount(t.Context(), email, f.hash, 128, users.RoleUser, true)
	require.NoError(t, err)
	require.NotEqual(t, target, replacement.ID)
	require.Error(t, database.GuardUploadRollback(t.Context(), f.admin))
}

func TestAccountDeletionConcurrentAdministrators(t *testing.T) {
	f := newRC34Fixture(t)
	a, ae := f.account(t, users.RoleAdmin, b4Secret)
	b, be := f.account(t, users.RoleAdmin, b4Secret)
	aa, as := f.login(t, ae, b4Secret)
	ba, bs := f.login(t, be, b4Secret)
	at, bt := rc35Issue(t, f, as, deleteOp(b)), rc35Issue(t, f, bs, deleteOp(a))
	holder, err := f.admin.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer holder.Rollback()
	_, err = holder.Exec(`SELECT id FROM users WHERE id=$1 FOR UPDATE`, b)
	require.NoError(t, err)
	first := rc35Async(t, f.h, rc35Request(t, f.h, "DELETE", rc35Users+"/"+b.String(), aa, at, `{}`))
	rc33WaitBlocked(t, f.admin, f.tag, rc35UserLockQuery)
	second := rc35Async(t, f.h, rc35Request(t, f.h, "DELETE", rc35Users+"/"+a.String(), ba, bt, `{}`))
	rc33WaitBlocked(t, f.admin, f.tag, rc34AdvisoryLock)
	require.NoError(t, holder.Commit())
	(<-first).check(t, 204, "")
	result := <-second
	require.NoError(t, result.err)
	require.Contains(t, []int{401, 403}, result.Status)
	var count int
	require.NoError(t, f.admin.QueryRow(`SELECT count(*) FROM users WHERE role='admin' AND blocked_at IS NULL`).Scan(&count))
	require.Equal(t, 1, count)
	for _, values := range []string{`{"blocked":false}`, `{"role":"admin"}`, `{"quota_bytes":"0"}`} {
		token := rc35Issue(t, f, as, rc34Update(b, values))
		rc35Send(f.h, rc35Request(t, f.h, "PATCH", rc35Users+"/"+b.String(), aa, token, values)).check(t, 409, "")
	}
}

func TestAccountDeletionUploadOwnerLock(t *testing.T) {
	f := newRC34Fixture(t)
	_, ae := f.account(t, users.RoleAdmin, b4Secret)
	aa, actor := f.login(t, ae, b4Secret)
	owner, _ := f.account(t, users.RoleUser, "")
	journal := files.NewUploadOperations(f.h.db)
	id, intent := uuid.New(), deletionIntent()
	require.NoError(t, journal.CreatePendingUpload(t.Context(), owner, id, intent))
	// T2 already holds owner; deletion must wait. The committed object is
	// subsequently purged as a file, with its terminal journal record intact.
	identity := storage.UploadIdentity{OperationID: id, Key: intent.StorageKey}
	_, err := f.h.store.PutUpload(t.Context(), identity, strings.NewReader("data"))
	require.NoError(t, err)
	token := rc35Issue(t, f, actor, deleteOp(owner))
	ready, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	finalized := make(chan error, 1)
	go func() {
		finalized <- journal.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error {
			close(ready)
			<-release
			sum := sha256.Sum256([]byte("data"))
			_, err := tx.Finalize(files.UploadedContent{Size: 4, MIME: "text/plain", SHA256: sum[:]})
			return err
		})
	}()
	<-ready
	deleting := rc35Async(t, f.h, rc35Request(t, f.h, "DELETE", rc35Users+"/"+owner.String(), aa, token, `{}`))
	rc33WaitBlocked(t, f.admin, f.tag, rc35UserLockQuery)
	once.Do(func() { close(release) })
	require.NoError(t, <-finalized)
	(<-deleting).check(t, 204, "")
	require.Error(t, journal.CreatePendingUpload(t.Context(), owner, uuid.New(), deletionIntent()))
	drainDeletion(t, f, owner)
	var state string
	require.NoError(t, f.admin.QueryRow(`SELECT state FROM upload_operations WHERE id=$1`, id).Scan(&state))
	require.Equal(t, "committed", state)
	_, err = f.h.store.Stat(t.Context(), intent.StorageKey)
	require.ErrorIs(t, err, storage.ErrNotFound)
}

type pausedDeletionJournal struct {
	*files.UploadOperations
	ready   chan files.PendingConfirmation
	release chan struct{}
	once    sync.Once
}

func (j *pausedDeletionJournal) ConfirmPendingUpload(ctx context.Context, owner, id uuid.UUID) (files.PendingConfirmation, error) {
	result, err := j.UploadOperations.ConfirmPendingUpload(ctx, owner, id)
	if err == nil {
		j.once.Do(func() { j.ready <- result; <-j.release })
	}
	return result, err
}
func TestAccountDeletionDelayedCopyCannotPublish(t *testing.T) {
	f := newRC34Fixture(t)
	_, ae := f.account(t, users.RoleAdmin, b4Secret)
	aa, actor := f.login(t, ae, b4Secret)
	owner, email := f.account(t, users.RoleUser, "")
	access, _ := f.login(t, email, "")
	status, body := f.h.upload(t, access, "copy.txt", []byte("source"), "")
	require.Equal(t, 201, status, string(body))
	source := decodeJSON[fileJSON](t, body)
	journal := &pausedDeletionJournal{UploadOperations: files.NewUploadOperations(f.h.db), ready: make(chan files.PendingConfirmation, 1), release: make(chan struct{})}
	var once sync.Once
	defer once.Do(func() { close(journal.release) })
	h := newConfiguredDBHarness(t, f.h.db, f.h.store, func(j *files.UploadOperations, s *storage.Local, p upload.Policy) (files.UploadWriter, error) {
		pipeline, err := upload.NewPipeline(journal, j, s, p)
		if err != nil {
			return nil, err
		}
		budget, err := resource.NewUploadBudget(resource.Defaults(), 0, s.Capacity)
		if err != nil {
			return nil, err
		}
		return pipeline.WithResources(budget), nil
	}, false, nil)
	pending := rc35Async(t, h, rc35Request(t, h, "POST", "/api/v1/files/"+source.ID.String()+"/copy", access, "", `{"destination_id":null}`))
	var confirmed files.PendingConfirmation
	select {
	case confirmed = <-journal.ready:
	case result := <-pending:
		t.Fatalf("copy returned before confirmation: %d %s %v", result.Status, result.Body, result.err)
	case <-time.After(5 * time.Second):
		t.Fatal("copy did not reach confirmation")
	}
	admitDeletion(t, f, aa, actor, owner)
	drainDeletion(t, f, owner)
	once.Do(func() { close(journal.release) })
	result := <-pending
	require.NoError(t, result.err)
	require.NotEqual(t, 201, result.Status)
	require.NoError(t, f.h.store.VerifyAccountUploadCleanup(t.Context(), storage.UploadIdentity{OperationID: confirmed.Operation.ID, Key: confirmed.Operation.StorageKey}))
}

func TestAccountDeletionResumableAndUnknownCommit(t *testing.T) {
	f := newRC34Fixture(t)
	_, ae := f.account(t, users.RoleAdmin, b4Secret)
	aa, actor := f.login(t, ae, b4Secret)
	owner, _ := f.account(t, users.RoleUser, "")
	journal := files.NewUploadOperations(f.h.db).WithDiskLimits(resource.Defaults(), f.h.store.Capacity)
	id, intent := uuid.New(), deletionIntent()
	intent.ExactReservation = true
	intent.Session = &files.UploadSessionIntent{RequestID: uuid.New(), Size: 8, ChunkBytes: testChunk, IdleTimeout: time.Minute}
	_, err := journal.StartSession(t.Context(), owner, id, intent, 128)
	require.NoError(t, err)
	unlock, err := f.h.store.LockUpload(id, false)
	require.NoError(t, err)
	defer func() { unlock() }()
	session, err := journal.ConfirmSession(t.Context(), owner, id)
	require.NoError(t, err)
	token := rc35Issue(t, f, actor, deleteOp(owner))
	cfg, err := pgx.ParseConfig(f.dsn)
	require.NoError(t, err)
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	var commits atomic.Int32
	var dropped atomic.Bool
	cfg.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &commitReplyDropConn{Conn: conn, commits: &commits, dropped: &dropped, dropAt: 1}, nil
	}
	faulty := stdlib.OpenDB(*cfg)
	defer faulty.Close()
	h := newConfiguredDBHarness(t, f.h.db, f.h.store, nil, false, func(deps *httpapi.Deps, a *auth.Service) {
		deps.Confirmations, err = administration.NewConfirmations(administration.New(faulty), a, testJWTSecret)
		require.NoError(t, err)
	})
	rc35Send(h, rc35Request(t, h, "DELETE", rc35Users+"/"+owner.String(), aa, token, `{}`)).check(t, 204, "")
	require.True(t, dropped.Load())
	require.Equal(t, 1, rc33AuditCount(t, f.admin, "delete_user"))
	_, err = journal.ConfirmSession(t.Context(), owner, id)
	require.Error(t, err)
	digest, err := f.h.store.WriteUploadPart(t.Context(), session.Identity(), 0, 8, 8, strings.NewReader("12345678"))
	require.NoError(t, err)
	_, err = journal.AcknowledgePart(t.Context(), owner, id, 0, 8, digest[:])
	require.Error(t, err)
	_, err = deletionJanitor(f).RunOnce(t.Context())
	require.Error(t, err)
	require.False(t, deletionCompleted(t, f, owner))
	unlock()
	unlock = func() {}
	_, err = journal.AcknowledgePart(t.Context(), owner, id, 0, 8, make([]byte, 32))
	require.Error(t, err)
	err = journal.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error {
		_, err := tx.Finalize(files.UploadedContent{Size: 8, MIME: "text/plain", SHA256: make([]byte, 32)})
		return err
	})
	require.Error(t, err)
	drainDeletion(t, f, owner)
	var reserved sql.NullInt64
	var proof bool
	require.NoError(t, f.admin.QueryRow(`SELECT disk_reserved_bytes,account_cleanup_confirmed FROM upload_operations WHERE id=$1`, id).Scan(&reserved, &proof))
	require.False(t, reserved.Valid)
	require.True(t, proof)
}

func TestAccountDeletionAdmissionWaitsAndRoleChangeLoses(t *testing.T) {
	f := newRC34Fixture(t)
	_, ae := f.account(t, users.RoleAdmin, b4Secret)
	access, actor := f.login(t, ae, b4Secret)
	owner, _ := f.account(t, users.RoleAdmin, "")
	deletion := rc35Issue(t, f, actor, deleteOp(owner))
	role := rc35Issue(t, f, actor, rc34Update(owner, `{"role":"user","blocked":true}`))
	holder, err := f.admin.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer holder.Rollback()
	_, err = holder.Exec(`SELECT id FROM users WHERE id=$1 FOR UPDATE`, owner)
	require.NoError(t, err)
	path := rc35Users + "/" + owner.String()
	first := rc35Async(t, f.h, rc35Request(t, f.h, "DELETE", path, access, deletion, `{}`))
	rc33WaitBlocked(t, f.admin, f.tag, rc35UserLockQuery)
	changed := rc35Async(t, f.h, rc35Request(t, f.h, "PATCH", path, access, role, `{"role":"user","blocked":true}`))
	rc33WaitBlocked(t, f.admin, f.tag, rc34AdvisoryLock)
	journal := files.NewUploadOperations(f.h.db)
	intent, id := deletionIntent(), uuid.New()
	waiting := make(chan error, 1)
	go func() { waiting <- journal.CreatePendingUpload(t.Context(), owner, id, intent) }()
	rc33WaitBlocked(t, f.admin, f.tag, "SELECT quota_bytes FROM users WHERE id = $1 FOR UPDATE")
	require.NoError(t, holder.Commit())
	(<-first).check(t, 204, "")
	(<-changed).check(t, 409, "")
	require.Error(t, <-waiting)
	var count int
	require.NoError(t, f.admin.QueryRow(`SELECT count(*) FROM upload_operations WHERE id=$1`, id).Scan(&count))
	require.Zero(t, count)
}

func TestAccountDeletionDelayedMultipartCannotPublish(t *testing.T) {
	f := newRC34Fixture(t)
	_, ae := f.account(t, users.RoleAdmin, b4Secret)
	aa, actor := f.login(t, ae, b4Secret)
	owner, email := f.account(t, users.RoleUser, "")
	access, _ := f.login(t, email, "")
	journal := &pausedDeletionJournal{UploadOperations: files.NewUploadOperations(f.h.db), ready: make(chan files.PendingConfirmation, 1), release: make(chan struct{})}
	var once sync.Once
	defer once.Do(func() { close(journal.release) })
	h := newConfiguredDBHarness(t, f.h.db, f.h.store, func(j *files.UploadOperations, s *storage.Local, p upload.Policy) (files.UploadWriter, error) {
		return upload.NewPipeline(journal, j, s, p)
	}, false, nil)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", "late.txt")
	require.NoError(t, err)
	_, err = part.Write([]byte("late"))
	require.NoError(t, err)
	require.NoError(t, mw.Close())
	req, err := http.NewRequestWithContext(t.Context(), "POST", h.server.URL+"/api/v1/files", &body)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	pending := rc35Async(t, h, req)
	var confirmed files.PendingConfirmation
	select {
	case confirmed = <-journal.ready:
	case result := <-pending:
		t.Fatalf("upload returned before confirmation: %d %v", result.Status, result.err)
	case <-time.After(5 * time.Second):
		t.Fatal("upload did not reach confirmation")
	}
	admitDeletion(t, f, aa, actor, owner)
	drainDeletion(t, f, owner)
	once.Do(func() { close(journal.release) })
	result := <-pending
	require.NoError(t, result.err)
	require.NotEqual(t, 201, result.Status)
	require.NoError(t, f.h.store.VerifyAccountUploadCleanup(t.Context(), storage.UploadIdentity{OperationID: confirmed.Operation.ID, Key: confirmed.Operation.StorageKey}))
}

func TestAccountDeletionSchema18UpgradePreservesContent(t *testing.T) {
	f := newRecoveryFixture(t)
	require.NoError(t, database.Down(t.Context(), f.db)) // schema 22
	require.NoError(t, database.Down(t.Context(), f.db)) // schema 21
	require.NoError(t, database.Down(t.Context(), f.db)) // schema 20
	require.NoError(t, database.Down(t.Context(), f.db)) // schema 19
	require.NoError(t, database.Down(t.Context(), f.db))
	version, dirty, err := database.Version(t.Context(), f.db)
	require.NoError(t, err)
	require.Equal(t, uint(18), version)
	require.False(t, dirty)
	hash := sha256.Sum256([]byte("legacy"))
	key := storage.NewKey()
	id := uuid.New()
	_, err = f.blobs.Put(t.Context(), key, strings.NewReader("legacy"))
	require.NoError(t, err)
	_, err = f.db.Exec(`INSERT INTO files(id,owner_id,name,size,mime,sha256,storage_key) VALUES($1,$2,'legacy.txt',6,'text/plain',$3,$4)`, id, f.owner, hash[:], key)
	require.NoError(t, err)
	require.NoError(t, database.Up(t.Context(), f.db))
	require.NoError(t, upload.CheckReady(t.Context(), f.db))
	record, err := files.NewPostgresRepository(f.db).FileByID(t.Context(), f.owner, id)
	require.NoError(t, err)
	require.Equal(t, key, record.StorageKey)
	require.Equal(t, hash[:], record.SHA256)
	account, err := users.NewPostgresStore(f.db).ByID(t.Context(), f.owner)
	require.NoError(t, err)
	require.NotEmpty(t, account.Email)
	var active bool
	require.NoError(t, f.db.QueryRow(`SELECT deletion_started_at IS NULL AND deleted_at IS NULL AND email IS NOT NULL FROM users WHERE id=$1`, f.owner).Scan(&active))
	require.True(t, active)
	report, err := maintenance.NewInspector(maintenance.NewPostgresStore(f.db), f.blobs, nil).Run(t.Context(), maintenance.FsckOptions{})
	require.NoError(t, err)
	require.Zero(t, report.Problems())
	require.Zero(t, report.OrphanCount)
}

func TestAccountDeletionRepeatUnknownCommitAndReplay(t *testing.T) {
	f := newRC34Fixture(t)
	_, email := f.account(t, users.RoleAdmin, b4Secret)
	access, actor := f.login(t, email, b4Secret)
	target, _ := f.account(t, users.RoleUser, "")
	admitDeletion(t, f, access, actor, target)
	for _, completed := range []bool{false, true} {
		if completed {
			drainDeletion(t, f, target)
		}
		var before string
		require.NoError(t, f.admin.QueryRow(`SELECT to_jsonb(u)::text FROM users u WHERE id=$1`, target).Scan(&before))
		token := rc35Issue(t, f, actor, deleteOp(target))
		db, dropped := dropCommitReply(t, f.dsn, 1)
		h := newConfiguredDBHarness(t, f.h.db, f.h.store, nil, false, func(deps *httpapi.Deps, a *auth.Service) {
			var err error
			deps.Confirmations, err = administration.NewConfirmations(administration.New(db), a, testJWTSecret)
			require.NoError(t, err)
		})
		path := rc35Users + "/" + target.String()
		rc35Send(h, rc35Request(t, h, "DELETE", path, access, token, `{}`)).check(t, 204, "")
		require.True(t, dropped.Load())
		rc35Send(f.h, rc35Request(t, f.h, "DELETE", path, access, token, `{}`)).check(t, 409, "invalid_confirmation")
		var after string
		require.NoError(t, f.admin.QueryRow(`SELECT to_jsonb(u)::text FROM users u WHERE id=$1`, target).Scan(&after))
		require.Equal(t, before, after)
		require.Equal(t, 1, rc33AuditCount(t, f.admin, "delete_user"))
	}
	// A definite rollback of the no-op's confirmation consumption must not
	// be mistaken for success by resolution. The same confirmation survives.
	token := rc35Issue(t, f, actor, deleteOp(target))
	_, err := f.admin.Exec(`CREATE FUNCTION fail_repeat_confirmation_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
        RAISE EXCEPTION 'injected confirmation commit rollback'; END $$;
        CREATE CONSTRAINT TRIGGER fail_repeat_confirmation_commit AFTER DELETE ON admin_confirmations
        DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION fail_repeat_confirmation_commit()`)
	require.NoError(t, err)
	path := rc35Users + "/" + target.String()
	rc35Send(f.h, rc35Request(t, f.h, "DELETE", path, access, token, `{}`)).check(t, 500, "internal_error")
	_, err = f.admin.Exec(`DROP TRIGGER fail_repeat_confirmation_commit ON admin_confirmations; DROP FUNCTION fail_repeat_confirmation_commit()`)
	require.NoError(t, err)
	rc35Send(f.h, rc35Request(t, f.h, "DELETE", path, access, token, `{}`)).check(t, 204, "")
	rc35Send(f.h, rc35Request(t, f.h, "DELETE", path, access, token, `{}`)).check(t, 409, "invalid_confirmation")
	require.Equal(t, 1, rc33AuditCount(t, f.admin, "delete_user"))
}

func TestAccountDeletionCommittedResumableStageRecovery(t *testing.T) {
	f := newRC34Fixture(t)
	_, email := f.account(t, users.RoleAdmin, b4Secret)
	access, actor := f.login(t, email, b4Secret)
	owner, _ := f.account(t, users.RoleUser, "")
	journal := files.NewUploadOperations(f.h.db).WithDiskLimits(resource.Defaults(), f.h.store.Capacity)
	id, intent := uuid.New(), deletionIntent()
	intent.ExactReservation = true
	intent.Session = &files.UploadSessionIntent{RequestID: uuid.New(), Size: 8, ChunkBytes: testChunk, IdleTimeout: time.Minute}
	session, err := journal.StartSession(t.Context(), owner, id, intent, 128)
	require.NoError(t, err)
	unlock, err := f.h.store.LockUpload(id, false)
	require.NoError(t, err)
	defer func() { unlock() }()
	data := "12345678"
	digest, err := f.h.store.WriteUploadPart(t.Context(), session.Identity(), 0, 8, 8, strings.NewReader(data))
	require.NoError(t, err)
	prefix := storage.ExtendUploadPrefix(make([]byte, 32), digest)
	_, err = journal.AcknowledgePart(t.Context(), owner, id, 0, 8, prefix[:])
	require.NoError(t, err)
	stage, published, _, err := f.h.store.OpenUploadStage(t.Context(), session.Identity(), true)
	require.NoError(t, err)
	require.NoError(t, f.h.store.PublishUploadStage(t.Context(), session.Identity(), stage, published))
	require.NoError(t, stage.Close())
	// Normal publication removes staging before T2. Reproduce a persisted
	// residual managed stage at the crash/restore boundary without a live writer.
	_, err = f.h.store.WriteUploadPart(t.Context(), session.Identity(), 0, 8, 8, strings.NewReader(data))
	require.NoError(t, err)
	require.NoError(t, journal.WithTx(t.Context(), owner, id, func(tx *files.UploadOperationTx) error {
		_, err := tx.Finalize(files.UploadedContent{Size: 8, MIME: "text/plain", SHA256: digest[:]})
		return err
	}))
	unlock()
	unlock = func() {}
	stage, _, _, err = f.h.store.OpenUploadStage(t.Context(), session.Identity(), false)
	require.NoError(t, err)
	require.NoError(t, stage.Close())
	var before string
	require.NoError(t, f.admin.QueryRow(`SELECT (to_jsonb(o)-'account_cleanup_confirmed')::text FROM upload_operations o WHERE id=$1`, id).Scan(&before))
	admitDeletion(t, f, access, actor, owner)
	_, err = deletionJanitor(f).RunOnce(t.Context())
	require.NoError(t, err)
	require.False(t, deletionCompleted(t, f, owner), "purged metadata alone cannot complete deletion")
	_, err = f.h.store.Stat(t.Context(), intent.StorageKey)
	require.ErrorIs(t, err, storage.ErrNotFound)
	require.Error(t, f.h.store.VerifyAccountUploadCleanup(t.Context(), session.Identity()))
	_, err = f.admin.Exec(`UPDATE users SET deleted_at=clock_timestamp(),email=NULL,quota_bytes=0,
        deletion_next_at=NULL,deletion_upload_cursor=NULL,deletion_file_cursor=NULL,deletion_folder_cursor=NULL,deletion_error_code=NULL WHERE id=$1`, owner)
	requireSQLState(t, err, "23514")
	drainDeletion(t, f, owner)
	require.NoError(t, f.h.store.VerifyAccountUploadCleanup(t.Context(), session.Identity()))
	var after string
	var proof bool
	require.NoError(t, f.admin.QueryRow(`SELECT (to_jsonb(o)-'account_cleanup_confirmed')::text,account_cleanup_confirmed FROM upload_operations o WHERE id=$1`, id).Scan(&after, &proof))
	require.Equal(t, before, after)
	require.True(t, proof)
}

type deletionFailingBlobs struct {
	storage.Storage
	failed map[string]bool
}

func (s deletionFailingBlobs) Delete(ctx context.Context, key string) error {
	if s.failed[key] {
		return fmt.Errorf("injected durable unlink failure")
	}
	return s.Storage.Delete(ctx, key)
}

func TestAccountDeletionVictimFailuresDoNotStarveLaterRows(t *testing.T) {
	f := newRC34Fixture(t)
	_, email := f.account(t, users.RoleAdmin, b4Secret)
	access, actor := f.login(t, email, b4Secret)
	owner, _ := f.account(t, users.RoleUser, "")
	digest := sha256.Sum256([]byte("x"))
	var lastFile, lastFolder uuid.UUID
	failedKeys := make(map[string]bool)
	for i := 1; i <= 33; i++ {
		name := "fail"
		if i == 33 {
			name = "healthy"
		}
		file := uuid.MustParse(fmt.Sprintf("00000000-0000-4000-8000-%012x", i))
		folder := uuid.MustParse(fmt.Sprintf("00000000-0000-4001-8000-%012x", i))
		key := storage.NewKey()
		if i < 33 {
			failedKeys[key] = true
		}
		_, err := f.h.store.Put(t.Context(), key, strings.NewReader("x"))
		require.NoError(t, err)
		_, err = f.admin.Exec(`INSERT INTO files(id,owner_id,name,size,mime,sha256,storage_key) VALUES($1,$2,$3,1,'text/plain',$4,$5)`, file, owner, fmt.Sprintf("%s-%02d", name, i), digest[:], key)
		require.NoError(t, err)
		_, err = f.admin.Exec(`INSERT INTO folders(id,owner_id,name) VALUES($1,$2,$3)`, folder, owner, fmt.Sprintf("%s-%02d", name, i))
		require.NoError(t, err)
		lastFile, lastFolder = file, folder
	}
	_, err := f.admin.Exec(`CREATE FUNCTION deletion_fail_victim() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
        IF OLD.name LIKE 'fail%' THEN RAISE EXCEPTION 'injected repeated victim failure'; END IF; RETURN OLD; END $$;
        CREATE TRIGGER deletion_fail_folder BEFORE DELETE ON folders FOR EACH ROW EXECUTE FUNCTION deletion_fail_victim();`)
	require.NoError(t, err)
	admitDeletion(t, f, access, actor, owner)
	for range 2 {
		deletionDue(t, f, owner)
		worker := maintenance.New(maintenance.NewPostgresStore(f.h.db), database.NewTransactor(f.h.db), deletionFailingBlobs{Storage: f.h.store, failed: failedKeys}, nil, time.Hour, f.h.log).
			WithAccountDeletion(f.h.db, files.NewUploadOperations(f.h.db), f.h.store)
		_, err = worker.RunOnce(t.Context())
		require.Error(t, err)
		require.False(t, deletionCompleted(t, f, owner))
	}
	var healthy, remaining int
	require.NoError(t, f.admin.QueryRow(`SELECT (SELECT count(*) FROM files WHERE id=$1)+(SELECT count(*) FROM folders WHERE id=$2),
        (SELECT count(*) FROM files WHERE owner_id=$3)+(SELECT count(*) FROM folders WHERE owner_id=$3)`, lastFile, lastFolder, owner).Scan(&healthy, &remaining))
	require.Zero(t, healthy)
	require.Equal(t, 64, remaining)
	for key := range failedKeys {
		_, err := f.h.store.Stat(t.Context(), key)
		require.NoError(t, err)
	}
	_, err = f.admin.Exec(`DROP TRIGGER deletion_fail_folder ON folders; DROP FUNCTION deletion_fail_victim()`)
	require.NoError(t, err)
	drainDeletion(t, f, owner)
}
