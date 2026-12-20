//go:build integration

package integration

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/storage"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

func batchFile(t *testing.T, h *harness, token, name, content, parent string) fileJSON {
	t.Helper()
	code, data := h.upload(t, token, name, []byte(content), parent)
	require.Equal(t, 201, code, string(data))
	return decodeJSON[fileJSON](t, data)
}

func TestBatchSourceCondition(t *testing.T) {
	f := newRecoveryFixture(t)
	h := newDBHarness(t, f.db, f.blobs, nil, false)
	_, token := h.userToken(t, 4096)
	_, other := h.userToken(t, 4096)
	a := h.createFolder(t, token, "Source", "").ID.String()
	b := h.createFolder(t, token, "Destination", "").ID.String()
	foreign := h.createFolder(t, other, "Private", "").ID.String()
	child := batchFile(t, h, token, "first", "a", a).ID.String()
	target := "/api/v1/files/" + child
	folder := "/api/v1/folders/" + a
	check := func(method, path, parent, payload string) int {
		req, err := http.NewRequestWithContext(t.Context(), method, h.server.URL+path, strings.NewReader(payload))
		if err != nil {
			t.Error(err)
			return 0
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("If-Source-Parent", parent)
		req.Header.Set("Content-Type", "application/json")
		response, err := h.server.Client().Do(req)
		if err != nil {
			t.Error(err)
			return 0
		}
		_ = response.Body.Close()
		return response.StatusCode
	}
	require.Equal(t, 400, check("DELETE", folder, "", ""))
	require.Equal(t, 404, check("DELETE", "/api/v1/folders/"+foreign, "root", ""))
	require.Equal(t, 404, check("PATCH", folder, "root", `{"parent_id":"`+foreign+`"}`))
	require.Equal(t, 409, check("PATCH", folder, "root", `{"parent_id":"`+a+`"}`))
	require.Equal(t, 200, check("PATCH", folder, "root", `{"parent_id":"`+b+`"}`))
	require.Equal(t, 409, check("PATCH", "/api/v1/folders/"+b, "root", `{"parent_id":"`+a+`"}`))
	require.Equal(t, 409, check("DELETE", folder, "root", ""))
	// The child cannot be operated on as a sibling of its selected parent.
	require.Equal(t, 409, check("DELETE", target, b, ""))
	require.Equal(t, 409, check("PATCH", target, "root", `{"folder_id":null}`))
	batchFile(t, h, token, "first", "b", b)
	require.Equal(t, 409, check("PATCH", target, a, `{"folder_id":"`+b+`"}`))
	// Either trash wins and the file is absent, or move wins and the stale
	// delete must fail under the owner lock.
	moved := make(chan int, 1)
	go func() { moved <- check("PATCH", target, a, `{"folder_id":null}`) }()
	deleted := check("DELETE", target, a, "")
	require.Contains(t, [][2]int{{200, 409}, {404, 204}}, [2]int{<-moved, deleted})
}

func TestBatchIndependentRestore(t *testing.T) {
	f := newRecoveryFixture(t)
	h := newDBHarness(t, f.db, f.blobs, nil, false)
	_, token := h.userToken(t, 4096)
	_, other := h.userToken(t, 4096)
	folder := h.createFolder(t, token, "root", "").ID.String()
	single := batchFile(t, h, token, "one", "1", folder)
	grouped := batchFile(t, h, token, "two", "2", folder)
	call := func(method, path, bearer string, body any, want int) []byte {
		t.Helper()
		code, data := h.json(t, method, "/api/v1/"+path, bearer, body)
		require.Equal(t, want, code, string(data))
		return data
	}
	call("DELETE", "files/"+single.ID.String(), token, nil, 204)
	call("DELETE", "folders/"+folder, token, nil, 204)
	page := decodeJSON[struct {
		Items []files.TrashItem `json:"items"`
	}](t, call("GET", "trash", token, nil, 200))
	require.Len(t, page.Items, 3)
	for _, item := range page.Items {
		require.Equal(t, item.ID == single.ID, item.Independent)
		if item.Kind != "file" {
			continue
		}
		path := "trash/file/" + item.ID.String() + "/restore"
		body := map[string]any{"expected_deleted_at": item.DeletedAt}
		if item.ID == grouped.ID {
			call("POST", path, token, body, 409)
			continue
		}
		call("POST", path, other, body, 404)
		call("POST", path, token, map[string]any{"expected_deleted_at": time.Unix(1, 0)}, 409)
		require.Contains(t, string(call("POST", path, token, body, 409)), "restore_destination_required")
		body["destination_id"] = nil
		clash := batchFile(t, h, token, "one", "new", "")
		call("POST", path, token, body, 409)
		call("DELETE", "files/"+clash.ID.String(), token, nil, 204)
		call("POST", path, token, body, 204)
	}
}

func TestWorkspaceCopyQuotaAndArchive(t *testing.T) {
	f := newRecoveryFixture(t)
	h := newBatchCopyHarness(t, f)
	owner, token := h.userToken(t, 9)
	dest := h.createFolder(t, token, "Copies", "")
	first := batchFile(t, h, token, "one.txt", "abc", "")
	second := batchFile(t, h, token, "two.txt", "def", "")
	code, _ := h.json(t, "PATCH", stars, token, map[string]any{
		"items": []files.StarTarget{{Kind: "file", ID: first.ID}}, "starred": true,
	})
	require.Equal(t, 204, code)
	// Only the first Copy fits. The second rejection must leave it usable.
	copyTo := func(id uuid.UUID, want int) []byte {
		t.Helper()
		code, data := h.json(t, "POST", "/api/v1/files/"+id.String()+"/copy", token, map[string]any{"destination_id": dest.ID})
		require.Equal(t, want, code, string(data))
		return data
	}
	duplicate := decodeJSON[fileJSON](t, copyTo(first.ID, 201))
	copyTo(second.ID, 413)
	require.NotEqual(t, first.ID, duplicate.ID)
	var count, keys, starred int
	require.NoError(t, f.db.QueryRow("SELECT count(*),count(DISTINCT storage_key),count(starred_at) FROM files WHERE owner_id=$1", owner.ID).Scan(&count, &keys, &starred))
	require.Equal(t, 3, count)
	require.Equal(t, 3, keys)
	require.Equal(t, 1, starred)
	_, used, err := files.NewPostgresRepository(f.db).QuotaUsage(t.Context(), owner.ID)
	require.NoError(t, err)
	require.EqualValues(t, 9, used)
	code, _ = h.json(t, "DELETE", "/api/v1/files/"+first.ID.String(), token, nil)
	require.Equal(t, 204, code)
	code, data := h.json(t, "GET", stars, token, nil)
	require.Equal(t, 200, code)
	require.Empty(t, decodeJSON[starPage](t, data).Items)
	ticket := archiveIssue(t, h, token, 201, archiveItem{"folder", dest.ID}, archiveItem{"file", second.ID})
	out := h.call(t, "GET", ticket.URL, "", nil, "")
	require.Equal(t, 200, out.Status)
	require.Equal(t, map[string]string{"Copies/": "", "Copies/one.txt": "abc", "two.txt": "def"}, archiveContents(t, out.Body))
}

func newBatchCopyHarness(t *testing.T, f *recoveryFixture) *harness {
	t.Helper()
	budget := copyRuntimeBudget(t, f.blobs)
	return newDBHarness(t, f.db, f.blobs, func(j *files.UploadOperations, s *storage.Local, policy upload.Policy) (files.UploadWriter, error) {
		p, err := upload.NewPipeline(j, j, s, policy)
		if err != nil {
			return nil, err
		}
		return p.WithResources(budget), nil
	}, false)
}

func TestBatchCopyAPI(t *testing.T) {
	f := newRecoveryFixture(t)
	h := newBatchCopyHarness(t, f)
	owner, token := h.userToken(t, 9)
	_, other := h.userToken(t, 4096)
	foreign := h.createFolder(t, other, "other", "")
	dest := h.createFolder(t, token, "dest", "")
	source := batchFile(t, h, token, "notes.txt", "abc", "")
	empty := batchFile(t, h, token, "empty", "", "")
	call := func(id uuid.UUID, bearer string, destination any, want int) fileJSON {
		t.Helper()
		code, data := h.json(t, "POST", "/api/v1/files/"+id.String()+"/copy", bearer, map[string]any{"destination_id": destination})
		require.Equal(t, want, code, string(data))
		if want == 201 {
			return decodeJSON[fileJSON](t, data)
		}
		return fileJSON{}
	}
	call(source.ID, "", nil, 401)
	call(source.ID, other, nil, 404)
	call(source.ID, token, foreign.ID, 404)
	code, _ := h.json(t, "POST", "/api/v1/files/"+source.ID.String()+"/copy", token, map[string]any{})
	require.Equal(t, 400, code)
	code, _ = h.json(t, "POST", "/api/v1/files/"+source.ID.String()+"/shares", token, map[string]int{"expires_in_seconds": 3600})
	require.Equal(t, 201, code)
	_, err := f.db.Exec("UPDATE files SET starred_at=now() WHERE id=$1", source.ID)
	require.NoError(t, err)
	same := call(source.ID, token, nil, 201)
	require.NotEqual(t, source.Name, same.Name)
	otherCopy := call(source.ID, token, dest.ID, 201)
	require.Equal(t, &dest.ID, otherCopy.FolderID)
	require.Equal(t, source.Name, otherCopy.Name)
	call(source.ID, token, nil, 413)
	require.Zero(t, call(empty.ID, token, nil, 201).Size)
	var keys, ops int
	require.NoError(t, f.db.QueryRow("SELECT count(DISTINCT storage_key),count(DISTINCT upload_operation_id) FROM files WHERE owner_id=$1", owner.ID).Scan(&keys, &ops))
	require.Equal(t, 5, keys)
	require.Equal(t, 5, ops)
	for _, copy := range []fileJSON{same, otherCopy} {
		require.NotEqual(t, source.ID, copy.ID)
		require.Equal(t, source.SHA256, copy.SHA256)
		var clean bool
		require.NoError(t, f.db.QueryRow("SELECT starred_at IS NULL AND NOT EXISTS(SELECT FROM shares WHERE file_id=$1) FROM files WHERE id=$1", copy.ID).Scan(&clean))
		require.True(t, clean)
	}
	_, used, err := files.NewPostgresRepository(f.db).QuotaUsage(t.Context(), owner.ID)
	require.NoError(t, err)
	require.EqualValues(t, 9, used)
	// Purging a copy must not revoke the source link or unlink either survivor.
	code, _ = h.json(t, "DELETE", "/api/v1/files/"+same.ID.String(), token, nil)
	require.Equal(t, 204, code)
	call(same.ID, token, nil, 404)
	code, _ = h.json(t, "POST", "/api/v1/trash/purge", token, map[string]any{"items": []files.TrashTarget{{Kind: "file", ID: same.ID}}})
	require.Equal(t, 202, code)
	_, err = maintenance.New(maintenance.NewPostgresStore(f.db), database.NewTransactor(f.db), f.blobs, nil, 7*24*time.Hour, nil).RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 4, h.fileCount(t, owner.ID))
	for _, file := range []fileJSON{source, otherCopy} {
		require.Equal(t, "abc", string(h.call(t, "GET", "/api/v1/files/"+file.ID.String()+"/content", token, nil, "").Body))
	}
	var linked bool
	require.NoError(t, f.db.QueryRow("SELECT EXISTS(SELECT FROM shares WHERE file_id=$1)", source.ID).Scan(&linked))
	require.True(t, linked)
}

type copyStore struct {
	*storage.Local
	put func(context.Context, storage.UploadIdentity, io.Reader) (int64, error)
}

func (s copyStore) PutUpload(ctx context.Context, id storage.UploadIdentity, r io.Reader) (int64, error) {
	return s.put(ctx, id, r)
}

func TestBatchCopySnapshotAndPurge(t *testing.T) {
	f := newRecoveryFixture(t)
	h := newDBHarness(t, f.db, f.blobs, nil, false)
	owner, token := h.userToken(t, 6)
	dest := h.createFolder(t, token, "dest", "")
	source := batchFile(t, h, token, "notes.txt", "abc", "")
	ready := make(chan storage.UploadIdentity, 1)
	resume := make(chan struct{})
	store := copyStore{f.blobs, func(ctx context.Context, id storage.UploadIdentity, r io.Reader) (int64, error) {
		ready <- id
		select {
		case <-resume:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		return f.blobs.PutUpload(ctx, id, r)
	}}
	j := f.repo.WithDiskLimits(resource.Defaults(), f.blobs.Capacity).WithFileLimit(2)
	p, err := upload.NewPipeline(j, j, store, integrationUploadPolicy())
	require.NoError(t, err)
	limits := resource.Defaults()
	limits.UploadsPerUser = 1
	budget, err := resource.NewUploadBudget(limits, 0, f.blobs.Capacity)
	require.NoError(t, err)
	p = p.WithResources(budget)
	svc, err := files.NewService(files.NewPostgresRepository(f.db), database.NewTransactor(f.db), f.blobs, testMaxUpload, nil).WithUploader(p)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	type result struct {
		file files.File
		err  error
	}
	done := make(chan result, 1)
	go func() { file, err := svc.Copy(ctx, owner.ID, source.ID, nil); done <- result{file, err} }()
	select {
	case id := <-ready:
		var reserved, disk int64
		require.NoError(t, f.db.QueryRow("SELECT reserved_bytes,disk_reserved_bytes FROM upload_operations WHERE id=$1 AND state='pending'", id.OperationID).Scan(&reserved, &disk))
		require.EqualValues(t, 3, reserved)
		require.Equal(t, reserved, disk)
	case res := <-done:
		t.Fatalf("copy never admitted: %v", res.err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_, err = svc.Update(ctx, owner.ID, source.ID, files.Update{MoveFolder: true, FolderID: &dest.ID})
	require.NoError(t, err)
	require.NoError(t, svc.Delete(ctx, owner.ID, source.ID))
	_, err = svc.PurgeTrash(ctx, owner.ID, []files.TrashTarget{{Kind: "file", ID: source.ID}})
	require.NoError(t, err)
	_, err = maintenance.New(maintenance.NewPostgresStore(f.db), database.NewTransactor(f.db), f.blobs, nil, 7*24*time.Hour, nil).RunOnce(ctx)
	require.NoError(t, err)
	require.Zero(t, h.fileCount(t, owner.ID))
	close(resume)
	res := <-done
	require.NoError(t, res.err)
	require.Equal(t, "abc", string(h.call(t, "GET", "/api/v1/files/"+res.file.ID.String()+"/content", token, nil, "").Body))
	require.Zero(t, p.Metrics().Active)
	release, err := budget.Acquire(ctx, owner.ID.String())
	require.NoError(t, err)
	release()
}

func TestBatchCopyFailures(t *testing.T) {
	f := newRecoveryFixture(t)
	h := newDBHarness(t, f.db, f.blobs, nil, false)
	owner, token := h.userToken(t, 4096)
	source := batchFile(t, h, token, "source", "abc", "")
	empty := batchFile(t, h, token, "empty", "", "")
	for _, mode := range []string{"oversize", "slots", "disk", "inodes", "capacity", "reader", "publication", "after_publish", "size", "sha", "destination", "wire", "unresolved"} {
		t.Run(mode, func(t *testing.T) {
			src := source
			want := 500
			var dropped func() bool
			var published atomic.Value
			before := h.fileCount(t, owner.ID)
			dest := h.createFolder(t, token, mode, "")
			budget := copyRuntimeBudget(t, f.blobs)
			fault := newDBHarness(t, f.db, f.blobs, func(j *files.UploadOperations, s *storage.Local, p upload.Policy) (files.UploadWriter, error) {
				var blobs upload.PipelineStorage = s
				exec := &completionExecutor{UploadExecutor: j}
				switch mode {
				case "oversize":
					p.MaxUploadBytes = 2
					want = 413
				case "slots":
					j = j.WithFileLimit(int64(before))
					src = empty
					want = 503
				case "disk":
					j = j.WithDiskLimits(resource.Defaults(), func() (resource.Capacity, error) { return resource.Capacity{}, nil })
					want = 503
				case "inodes":
					j = j.WithDiskLimits(resource.Defaults(), func() (resource.Capacity, error) { return resource.Capacity{Bytes: 1 << 32, InodesKnown: true}, nil })
					want = 503
				case "capacity":
					var err error
					j, err = files.NewCapacityBoundUploadOperations(f.db, 1)
					if err != nil {
						return nil, err
					}
					want = 503
				case "wire", "unresolved":
					// T1, confirmation, filesystem-locked confirmation, preflight, then the publication COMMIT.
					db, flag := dropCommitReply(t, f.dsn, 5)
					dropped = flag.Load
					j = files.NewUploadOperations(db)
					if mode == "unresolved" {
						exec.t3 = func(context.Context, func() error) error { return io.ErrUnexpectedEOF }
						want = 503
					} else {
						want = 201
					}
				default:
					blobs = copyStore{s, func(ctx context.Context, id storage.UploadIdentity, r io.Reader) (int64, error) {
						switch mode {
						case "reader":
							r = io.MultiReader(io.LimitReader(r, 1), brokenUploadReader{})
						case "publication":
							return 0, io.ErrUnexpectedEOF
						case "size":
							r = io.LimitReader(r, 2)
						}
						n, err := s.PutUpload(ctx, id, r)
						if err != nil {
							return n, err
						}
						published.Store(id.Key)
						if mode == "after_publish" {
							return n, io.ErrUnexpectedEOF
						}
						if mode == "destination" {
							_, err = f.db.ExecContext(ctx, "UPDATE folders SET deleted_at=now() WHERE id=$1", dest.ID)
						}
						return n, err
					}}
					if mode == "size" || mode == "sha" {
						want = 409
					}
					if mode == "destination" {
						want = 404
					}
				}
				exec.UploadExecutor = j
				pipeline, err := upload.NewPipeline(j, exec, blobs, p)
				if err != nil {
					return nil, err
				}
				return pipeline.WithResources(budget), nil
			}, false)
			if mode == "sha" {
				_, err := f.db.Exec("UPDATE files SET sha256=decode(repeat('00',32),'hex') WHERE id=$1", src.ID)
				require.NoError(t, err)
				defer func() {
					_, err := f.db.Exec("UPDATE files SET sha256=decode($1,'hex') WHERE id=$2", source.SHA256, source.ID)
					require.NoError(t, err)
				}()
			}
			status, data := fault.json(t, "POST", "/api/v1/files/"+src.ID.String()+"/copy", token, map[string]any{"destination_id": dest.ID})
			active, _ := budget.Snapshot()
			require.Zero(t, active)
			require.Equal(t, want, status, string(data))
			if want == 500 {
				require.Contains(t, string(data), "copy_failed")
			}
			if dropped != nil {
				require.True(t, dropped())
				if mode == "unresolved" {
					require.Contains(t, string(data), "copy_outcome_unknown")
				}
				before++
				var key string
				require.NoError(t, f.db.QueryRow("SELECT storage_key FROM files WHERE folder_id=$1", dest.ID).Scan(&key))
				_, err := f.blobs.Stat(t.Context(), key)
				require.NoError(t, err)
			}
			require.Equal(t, before, h.fileCount(t, owner.ID))
			if published, ok := published.Load().(string); ok {
				_, err := f.blobs.Stat(t.Context(), published)
				require.NoError(t, err, "only reconciliation may remove published bytes")
				var state string
				require.NoError(t, f.db.QueryRow("SELECT state FROM upload_operations WHERE storage_key=$1", published).Scan(&state))
				require.Equal(t, "aborted", state)
			}
		})
	}
}
