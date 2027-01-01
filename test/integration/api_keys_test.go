//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/apikey"
	"github.com/yaretsuo/gocloudengine/internal/auth"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpapi"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

const keysPath = "/api/v1/me/api-keys"

type issuedKey struct {
	ID  uuid.UUID
	Key string
}

func keyIntent(mask apikey.Mask) map[string]any {
	return map[string]any{"name": "script", "request_id": uuid.New(), "permissions": mask.Names(), "expires_in_days": 90, "current_password": testPassword}
}
func issueKey(t *testing.T, h *harness, jwt string, mask apikey.Mask) issuedKey {
	t.Helper()
	result := decodeJSON[issuedKey](t, versionCall(t, h, jwt, "POST", keysPath, keyIntent(mask), 201))
	require.True(t, strings.HasPrefix(result.Key, apikey.Prefix))
	return result
}

func TestPersonalKeyLifecycle(t *testing.T) {
	var logs bytes.Buffer
	h := newConfiguredDBHarness(t, testDB, nil, nil, false, func(d *httpapi.Deps, _ *auth.Service) { d.Log = slog.New(slog.NewJSONHandler(&logs, nil)) })
	u, jwt := h.userToken(t, 4096)
	_, other := h.userToken(t, 4096)
	in := keyIntent(15)
	in["current_password"] = "wrong"
	versionCall(t, h, jwt, "POST", keysPath, in, 401)
	in["current_password"] = testPassword
	key := decodeJSON[issuedKey](t, versionCall(t, h, jwt, "POST", keysPath, in, 201))
	versionCall(t, h, jwt, "POST", keysPath, in, 409)
	versionCall(t, h, key.Key, "GET", "/api/v1/files", nil, 200)
	bad := key.Key[:45] + "A" + key.Key[46:]
	if bad == key.Key {
		bad = key.Key[:45] + "B" + key.Key[46:]
	}
	versionCall(t, h, bad, "GET", "/api/v1/files", nil, 401)
	r := h.call(t, "GET", keysPath, jwt, nil, "")
	require.Equal(t, "no-store", r.Header.Get("Cache-Control"))
	var hash []byte
	var events int
	require.NoError(t, h.db.QueryRow("SELECT secret_hash FROM personal_api_keys WHERE id=$1 AND last_used_at IS NOT NULL", key.ID).Scan(&hash))
	require.Len(t, hash, 32)
	for _, s := range []string{string(r.Body), logs.String()} {
		require.NotContains(t, s, key.Key)
		require.NotContains(t, s, hex.EncodeToString(hash))
		require.NotContains(t, s, testPassword)
	}
	require.Contains(t, logs.String(), key.ID.String())
	require.NotContains(t, string(versionCall(t, h, other, "GET", keysPath, nil, 200)), key.ID.String())
	path := keysPath + "/" + key.ID.String()
	versionCall(t, h, other, "DELETE", path, nil, 404)
	for range 2 {
		versionCall(t, h, jwt, "DELETE", path, nil, 204)
	}
	versionCall(t, h, key.Key, "GET", "/api/v1/files", nil, 401)
	require.NoError(t, h.db.QueryRow("SELECT count(*) FROM admin_audit WHERE api_key_id=$1 AND target_id=$2 AND api_key_permissions=15", key.ID, u.ID).Scan(&events))
	require.Equal(t, 2, events)
	k := issueKey(t, h, jwt, 2)
	_, err := h.db.Exec("UPDATE users SET blocked_at=now() WHERE id=$1", u.ID)
	require.NoError(t, err)
	_, err = h.db.Exec("UPDATE users SET blocked_at=NULL WHERE id=$1", u.ID)
	require.NoError(t, err)
	versionCall(t, h, k.Key, "GET", "/api/v1/files", nil, 401)
	versionCall(t, h, jwt, "POST", keysPath, in, 401)
}

func TestPersonalKeyTOTP(t *testing.T) {
	f := newRC34Fixture(t)
	_, email := f.account(t, users.RoleAdmin, b4Secret)
	prev, code, _, bad := passwordCodes(t, b4Secret)
	pair, err := f.auth.Login(t.Context(), email, testPassword, prev, "")
	require.NoError(t, err)
	in := keyIntent(15)
	for _, v := range []string{"", bad, prev} {
		in["totp_code"] = v
		versionCall(t, f.h, pair.AccessToken, "POST", keysPath, in, 401)
	}
	in["totp_code"] = code
	k := decodeJSON[issuedKey](t, versionCall(t, f.h, pair.AccessToken, "POST", keysPath, in, 201))
	in["request_id"] = uuid.New()
	versionCall(t, f.h, pair.AccessToken, "POST", keysPath, in, 401)
	versionCall(t, f.h, pair.AccessToken, "POST", keysPath, in, 429)
	versionCall(t, f.h, k.Key, "GET", "/api/v1/admin/users", nil, 403)
	versionCall(t, f.h, k.Key, "GET", "/api/v1/files", nil, 200)
}

var personalKeyMatrix = []struct {
	bits   int
	routes string
}{
	{1, "GET/files/upload-limits POST/files GET/upload-sessions POST/upload-sessions GET/upload-sessions/requests/X GET/upload-sessions/X DELETE/upload-sessions/X PUT/upload-sessions/X/parts/0 POST/upload-sessions/X/finalize"},
	{2, "GET/files GET/files/X GET/files/X/content HEAD/files/X/content GET/files/X/versions GET/files/X/versions/X/content HEAD/files/X/versions/X/content GET/folders GET/folders/X GET/folders/X/path GET/search GET/starred GET/trash GET/trash/purge-status"},
	{4, "POST/folders PATCH/files/X PATCH/folders/X PATCH/starred"},
	{8, "DELETE/files/X DELETE/folders/X DELETE/files/X/versions/X POST/trash/purge"},
	{6, "POST/files/X/copy POST/files/X/versions/X/restore POST/trash/file/X/restore"},
	{0, "GET/me PATCH/me/preferences GET/me/api-keys POST/me/api-keys DELETE/me/api-keys/X GET/admin/audit POST/auth/login POST/auth/refresh POST/auth/password/change POST/auth/otp/setup POST/files/X/media GET/media/X POST/files/X/download-ticket POST/files/X/versions/X/download-ticket POST/archives/download-ticket POST/trash/empty GET/shares POST/files/X/shares DELETE/shares/X GET/future"},
}

func TestPersonalKeyMatrix(t *testing.T) {
	f := newRecoveryFixture(t)
	owner, jwt := versionHarness(t, f).userToken(t, 4096)
	for mask := 1; mask <= 15; mask++ {
		t.Run(fmt.Sprint(mask), func(t *testing.T) {
			h := versionHarness(t, f)
			k := issueKey(t, h, jwt, apikey.Mask(mask))
			id := uuid.NewString()
			for _, group := range personalKeyMatrix {
				h = versionHarness(t, f)
				for _, route := range strings.Fields(group.routes) {
					method, path, _ := strings.Cut(route, "/")
					status, _ := h.json(t, method, "/api/v1/"+strings.ReplaceAll(path, "X", id), k.Key, nil)
					if group.bits == 0 || mask&group.bits != group.bits {
						require.Equal(t, 403, status, route)
					} else {
						require.Contains(t, []int{200, 400, 404, 409, 411, 415, 422}, status, route)
					}
				}
			}
			for _, bits := range []int{3, 7} {
				in := map[string]any{"check_name": true, "request_id": uuid.New(), "size": 0, "name": "x"}
				if bits == 7 {
					in["replace_file_id"] = uuid.New()
					in["expected_generation"] = 1
				}
				status, _ := h.json(t, "POST", sessionAPI, k.Key, in)
				require.Equal(t, mask&bits == bits, status != 403)
			}
		})
	}
	var count int
	require.NoError(t, f.db.QueryRow("SELECT count(*) FROM personal_api_keys WHERE owner_id=$1", owner.ID).Scan(&count))
	require.Equal(t, 15, count)
}

func TestPersonalKeySessions(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	_, jwt := h.userToken(t, 5)
	_, other := h.userToken(t, 10)
	a, b, c := issueKey(t, h, jwt, 1), issueKey(t, h, jwt, 15), issueKey(t, h, other, 15)
	request := uuid.New()
	in := map[string]any{"request_id": request, "size": 5, "name": "x"}
	s := readSessionView(t, h, "POST", sessionAPI, a.Key, in, 201)
	path := sessionAPI + "/" + s.ID.String()
	for _, key := range []string{b.Key, c.Key} {
		versionCall(t, h, key, "GET", path, nil, 404)
		versionCall(t, h, key, "DELETE", path, nil, 404)
		versionCall(t, h, key, "POST", path+"/finalize", nil, 404)
		versionCall(t, h, key, "GET", sessionAPI+"/requests/"+request.String(), nil, 404)
		require.Equal(t, 404, h.call(t, "PUT", path+"/parts/0", key, bytes.NewBufferString("hello"), "application/octet-stream").Status)
		require.JSONEq(t, "[]", string(versionCall(t, h, key, "GET", sessionAPI, nil, 200)))
	}
	versionCall(t, h, b.Key, "POST", sessionAPI, in, 409)
	in["request_id"] = uuid.New()
	versionCall(t, h, b.Key, "POST", sessionAPI, in, 413)
	require.Equal(t, 200, h.call(t, "PUT", path+"/parts/0", a.Key, bytes.NewBufferString("hello"), "application/octet-stream").Status)
	versionCall(t, h, a.Key, "POST", path+"/finalize", nil, 202)
	result := versionResult(t, h, a.Key, path)
	require.Equal(t, "committed", result.State)
	file := "/api/v1/files/" + result.FileID.String()
	versionCall(t, h, a.Key, "GET", file, nil, 403)
	versionCall(t, h, c.Key, "GET", file, nil, 404)
	versionCall(t, h, b.Key, "GET", file+"/content", nil, 200)
	in["size"] = 0
	s = readSessionView(t, h, "POST", sessionAPI, b.Key, in, 201)
	versionCall(t, h, b.Key, "DELETE", sessionAPI+"/"+s.ID.String(), nil, 200)
}

func TestPersonalKeyRevocationFence(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	u, jwt := h.userToken(t, 100)
	status, raw := h.upload(t, jwt, "original", []byte("old"), "")
	require.Equal(t, 201, status)
	id := decodeJSON[fileJSON](t, raw).ID
	replaceContent(t, h, jwt, id, 1, "new")
	file := "/api/v1/files/" + id.String()
	a := issueKey(t, h, jwt, 15)
	s := readSessionView(t, h, "POST", sessionAPI, a.Key, map[string]any{"request_id": uuid.New(), "size": 3, "name": "x"}, 201)
	path := sessionAPI + "/" + s.ID.String()
	require.Equal(t, 200, h.call(t, "PUT", path+"/parts/0", a.Key, bytes.NewBufferString("abc"), "application/octet-stream").Status)
	// Hold the owner lock as in HTTP revoke. Folder creation, version restore
	// and detached publication must all fail after the revocation commits.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tx, err := f.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, "SELECT id FROM users WHERE id=$1 FOR UPDATE", u.ID)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "UPDATE personal_api_keys SET revoked_at=now(),revocation_reason='owner' WHERE id=$1", a.ID)
	require.NoError(t, err)
	publish := make(chan error, 1)
	go func() {
		publish <- f.repo.WithTx(ctx, u.ID, s.ID, func(op *files.UploadOperationTx) error {
			_, e := op.Finalize(files.UploadedContent{Size: 3, MIME: "text/plain", SHA256: make([]byte, 32)})
			return e
		})
	}()
	write := make(chan int, 1)
	go func() {
		status, _ := h.json(t, "POST", "/api/v1/folders", a.Key, map[string]any{"name": "blocked"})
		write <- status
	}()
	restore := make(chan int, 1)
	go func() {
		status, _ := h.json(t, "POST", file+"/versions/"+id.String()+"/restore", a.Key, map[string]any{"request_id": uuid.New(), "expected_generation": 2})
		restore <- status
	}()
	require.Eventually(t, func() bool {
		var n int
		return f.db.QueryRowContext(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query ILIKE '%users%FOR UPDATE%'").Scan(&n) == nil && n >= 3
	}, 3*time.Second, 10*time.Millisecond)
	require.NoError(t, tx.Commit())
	require.ErrorIs(t, <-publish, files.ErrUploadTerminal)
	require.Equal(t, 401, <-write)
	require.Equal(t, 401, <-restore)
	require.Equal(t, "new", string(versionCall(t, h, jwt, "GET", file+"/content", nil, 200)))
	var ok bool
	require.NoError(t, f.db.QueryRow("SELECT state='aborted' AND reserved_bytes=0 AND failure_code='key_revoked' FROM upload_operations WHERE id=$1", s.ID).Scan(&ok))
	require.True(t, ok)
	versionCall(t, h, a.Key, "GET", path, nil, 401)
	require.NoError(t, f.db.QueryRow("SELECT NOT EXISTS(SELECT FROM files WHERE owner_id=$1 AND id<>$2) AND NOT EXISTS(SELECT FROM folders WHERE owner_id=$1)", u.ID, id).Scan(&ok))
	require.True(t, ok)
}

func TestPersonalKeyVersions(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	_, jwt := h.userToken(t, 100)
	a, b := issueKey(t, h, jwt, 15), issueKey(t, h, jwt, 15)
	status, raw := h.upload(t, a.Key, "original", []byte("old"), "")
	require.Equal(t, 201, status)
	id := decodeJSON[fileJSON](t, raw).ID
	replaceContent(t, h, a.Key, id, 1, "new")
	history := "/api/v1/files/" + id.String() + "/versions"
	list := decodeJSON[[]files.Version](t, versionCall(t, h, b.Key, "GET", history, nil, 200))
	action := map[string]any{"request_id": uuid.New(), "expected_generation": 2}
	restore := history + "/" + id.String() + "/restore"
	versionCall(t, h, a.Key, "POST", restore, action, 204)
	versionCall(t, h, b.Key, "POST", restore, action, 409)
	action["request_id"] = uuid.New()
	action["expected_generation"] = 3
	versionCall(t, h, b.Key, "DELETE", history+"/"+list[0].VersionID.String(), action, 204)
}

func TestPersonalKeyMigration(t *testing.T) {
	db, id := legacyMigrationFixture(t, 22)
	_, err := db.Exec("UPDATE users SET start_page='files' WHERE id=$1", id)
	require.NoError(t, err)
	require.NoError(t, database.Up(t.Context(), db))
	var ok bool
	require.NoError(t, db.QueryRow("SELECT start_page='files' AND NOT EXISTS(SELECT FROM personal_api_keys) AND NOT EXISTS(SELECT FROM upload_operations WHERE api_key_id IS NOT NULL) FROM users WHERE id=$1", id).Scan(&ok))
	require.True(t, ok)
}

func TestPersonalKeyLimits(t *testing.T) {
	h := newHarness(t)
	u, jwt := h.userToken(t, 100)
	key := issueKey(t, h, jwt, 2)
	limited := false
	for range 50 {
		response := h.call(t, http.MethodGet, "/api/v1/files", key.Key, nil, "")
		if response.Status == 429 {
			limited = true
			require.NotEmpty(t, response.Header.Get("Retry-After"))
			break
		}
		require.Equal(t, 200, response.Status)
	}
	require.True(t, limited)
	_, err := h.db.Exec(`INSERT INTO personal_api_keys(id,owner_id,creation_request_id,name,secret_hash,permissions,security_version,expires_at)
 SELECT gen_random_uuid(),$1,gen_random_uuid(),'limit',decode(md5(i::text)||md5(i::text),'hex'),2,1,now()+interval '1 hour' FROM generate_series(1,19) i`, u.ID)
	require.NoError(t, err)
	versionCall(t, h, jwt, "POST", keysPath, keyIntent(1), 409)
}

// Pause immediately after fsync or publication, before acknowledgement or T2.
type pausedKeyUpload struct {
	*storage.Local
	part           bool
	ready, proceed chan struct{}
}

func (s pausedKeyUpload) pause(ctx context.Context) error {
	close(s.ready)
	select {
	case <-s.proceed:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s pausedKeyUpload) PublishUploadStage(ctx context.Context, id storage.UploadIdentity, f *os.File, published bool) error {
	if err := s.Local.PublishUploadStage(ctx, id, f, published); err != nil {
		return err
	}
	return s.pause(ctx)
}
func (s pausedKeyUpload) WriteUploadPart(ctx context.Context, id storage.UploadIdentity, from, length, size int64, reader io.Reader) ([32]byte, error) {
	hash, err := s.Local.WriteUploadPart(ctx, id, from, length, size, reader)
	if err == nil && s.part {
		err = s.pause(ctx)
	}
	return hash, err
}

func TestPersonalKeyRevokeInFlight(t *testing.T) {
	for _, phase := range []string{"part", "publish", "replace"} {
		t.Run(phase, func(t *testing.T) {
			part := phase == "part"
			f := newRecoveryFixture(t)
			store := pausedKeyUpload{f.blobs, part, make(chan struct{}), make(chan struct{})}
			sessions := sessionFixture(t, f.repo, store, resource.Defaults(), f.blobs.Capacity)
			h := newDBHarness(t, f.db, f.blobs, nil, false, sessions)
			u, jwt := h.userToken(t, 100)
			intent := map[string]any{"size": 3, "request_id": uuid.New(), "name": "race"}
			var original uuid.UUID
			rights := apikey.Upload
			if phase == "replace" {
				status, raw := h.upload(t, jwt, "original", []byte("old"), "")
				require.Equal(t, 201, status)
				original = decodeJSON[fileJSON](t, raw).ID
				intent["replace_file_id"], intent["expected_generation"] = original, 1
				rights |= apikey.Read | apikey.Write
			}
			k := issueKey(t, h, jwt, rights)
			s := readSessionView(t, h, "POST", sessionAPI, k.Key, intent, 201)
			path := sessionAPI + "/" + s.ID.String()
			done := make(chan int, 1)
			go func() {
				done <- h.call(t, "PUT", path+"/parts/0", k.Key, bytes.NewBufferString("abc"), "application/octet-stream").Status
			}()
			if !part {
				require.Equal(t, 200, <-done)
				versionCall(t, h, k.Key, "POST", path+"/finalize", nil, 202)
			}
			select {
			case <-store.ready:
			case <-time.After(5 * time.Second):
				t.Fatal("operation stalled")
			}
			versionCall(t, h, jwt, "DELETE", keysPath+"/"+k.ID.String(), nil, 204)
			close(store.proceed)
			if part {
				require.NotEqual(t, 200, <-done)
			}
			require.Eventually(t, func() bool {
				unlock, err := f.blobs.LockUpload(s.ID, false)
				if err != nil {
					return false
				}
				unlock()
				return true
			}, 5*time.Second, time.Millisecond*10)
			var ok bool
			require.NoError(t, f.db.QueryRow(`SELECT state='aborted' AND reserved_bytes=0 AND failure_code='key_revoked' AND
 NOT EXISTS(SELECT FROM files WHERE owner_id=$2 AND id<>$3) FROM upload_operations WHERE id=$1`, s.ID, u.ID, original).Scan(&ok))
			require.True(t, ok)
			if phase == "replace" {
				require.Equal(t, "old", string(versionCall(t, h, jwt, "GET", "/api/v1/files/"+original.String()+"/content", nil, 200)))
			}
		})
	}
}

func TestPersonalKeyExpiryAndSecurity(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	u, jwt := h.userToken(t, 100)
	id, raw, hash := apikey.Generate()
	_, err := f.db.Exec(`INSERT INTO personal_api_keys(id,owner_id,creation_request_id,name,secret_hash,permissions,security_version,created_at,expires_at)
 VALUES($1,$2,gen_random_uuid(),'expired',$3,15,1,now()-interval '2 hours',now()-interval '1 hour')`, id, u.ID, hash)
	require.NoError(t, err)
	versionCall(t, h, raw, "GET", "/api/v1/files", nil, 401)
	require.Contains(t, string(versionCall(t, h, jwt, "GET", keysPath, nil, 200)), "expired")
	for _, change := range []string{"password_hash='changed'", "otp_secret='JBSWY3DPEHPK3PXP'", "security_version=security_version+1"} {
		h = versionHarness(t, f)
		u, jwt = h.userToken(t, 100)
		k := issueKey(t, h, jwt, 15)
		_, err := f.db.Exec("UPDATE users SET "+change+" WHERE id=$1", u.ID)
		require.NoError(t, err)
		versionCall(t, h, k.Key, "GET", "/api/v1/files", nil, 401)
	}
}

func TestPersonalKeyCreationRaceAndRollback(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	_, jwt := h.userToken(t, 4096)
	in := keyIntent(15)
	done := make(chan int, 2)
	for range 2 {
		go func() {
			status, _ := h.json(t, "POST", keysPath, jwt, in)
			done <- status
		}()
	}
	require.ElementsMatch(t, []int{201, 409}, []int{<-done, <-done})
	// The audit record is mandatory. A failed insert cannot issue a credential.
	_, err := f.db.Exec("ALTER TABLE admin_audit ADD CONSTRAINT reject_new_key CHECK (action<>'create_api_key') NOT VALID")
	require.NoError(t, err)
	b := versionCall(t, h, jwt, "POST", keysPath, keyIntent(15), 503)
	require.NotContains(t, string(b), apikey.Prefix)
	var count int
	require.NoError(t, f.db.QueryRow("SELECT count(*) FROM personal_api_keys").Scan(&count))
	require.Equal(t, 1, count)
}

func TestPersonalKeyZeroByteAndSessionBoundary(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	_, jwt := h.userToken(t, 4096)
	k := issueKey(t, h, jwt, 1)
	mk := func(token string) string {
		view := readSessionView(t, h, "POST", sessionAPI, token, map[string]any{"size": 0, "request_id": uuid.New(), "name": "empty.txt"}, 201)
		return sessionAPI + "/" + view.ID.String()
	}
	path := mk(jwt)
	versionCall(t, h, k.Key, "GET", path, nil, 404)
	versionCall(t, h, k.Key, "POST", path+"/finalize", nil, 404)
	versionCall(t, h, k.Key, "DELETE", path, nil, 404)
	path = mk(k.Key)
	versionCall(t, h, k.Key, "POST", path+"/finalize", nil, 202)
	v := versionResult(t, h, k.Key, path)
	require.Equal(t, "committed", v.State)
	require.NotContains(t, string(versionCall(t, h, k.Key, "GET", path, nil, 200)), "published_name")
	// Copy requires the production pipeline's resource budget.
	h = newDBHarness(t, f.db, f.blobs, func(j *files.UploadOperations, b *storage.Local, p upload.Policy) (files.UploadWriter, error) {
		budget, err := resource.NewUploadBudget(resource.Defaults(), 0, b.Capacity)
		if err != nil {
			return nil, err
		}
		writer, err := upload.NewPipeline(j, j, b, p)
		if err != nil {
			return nil, err
		}
		return writer.WithResources(budget), nil
	}, false)
	readWrite := issueKey(t, h, jwt, 6)
	file := "/api/v1/files/" + v.FileID.String()
	versionCall(t, h, readWrite.Key, "POST", file+"/copy", map[string]any{"destination_id": nil}, 201)
	write := issueKey(t, h, jwt, 4)
	versionCall(t, h, write.Key, "PATCH", file, map[string]any{"name": "new.txt"}, 204)
	versionCall(t, h, write.Key, "GET", file, nil, 403)
	versionCall(t, h, "", "GET", file+"?api_key="+k.Key, nil, 401)
}

func TestPersonalKeyMissingAtPublication(t *testing.T) {
	f := newRecoveryFixture(t)
	h := versionHarness(t, f)
	u, jwt := h.userToken(t, 4096)
	k := issueKey(t, h, jwt, 1)
	s := readSessionView(t, h, "POST", sessionAPI, k.Key, map[string]any{"size": 0, "name": "lost", "request_id": uuid.New()}, 201)
	// Simulate missing key metadata without the normal revocation trigger.
	// A detached worker must independently reject this still-pending intent.
	_, err := f.db.Exec("DELETE FROM personal_api_keys WHERE id=$1", k.ID)
	require.NoError(t, err)
	err = f.repo.WithTx(t.Context(), u.ID, s.ID, func(tx *files.UploadOperationTx) error {
		_, e := tx.Finalize(files.UploadedContent{MIME: "text/plain", SHA256: make([]byte, 32)})
		return e
	})
	require.ErrorContains(t, err, "invalid or expired API key")
}

func TestPersonalKeySharedRateLimits(t *testing.T) {
	h := newHarness(t)
	_, jwt := h.userToken(t, 4096)
	_, other := h.userToken(t, 4096)
	keys := []issuedKey{issueKey(t, h, jwt, 2), issueKey(t, h, jwt, 2), issueKey(t, h, jwt, 2)}
	independent := issueKey(t, h, other, 2)
	// Stay below the burst for each key while jointly exhausting the owner.
	limited := false
	for i := range 57 {
		r := h.call(t, "GET", "/api/v1/files", keys[i%3].Key, nil, "")
		if r.Status == 429 {
			limited = true
			break
		}
		require.Equal(t, 200, r.Status)
	}
	require.True(t, limited)
	versionCall(t, h, independent.Key, "GET", "/api/v1/files", nil, 200)
	// Unauthenticated attempts consume only the IP budget.
	for range 120 {
		r := h.call(t, "GET", "/api/v1/files", apikey.Prefix+"bad", nil, "")
		if r.Status == 429 {
			require.NotEmpty(t, r.Header.Get("Retry-After"))
			return
		}
		require.Equal(t, 401, r.Status)
	}
	t.Fatal("missing IP limit")
}
