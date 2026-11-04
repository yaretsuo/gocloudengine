//go:build integration

package integration

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
)

// gateRepo preserves the real transaction-bound repository while allowing the
// test to pause immediately after the first operation acquires the owner lock.
type gateRepo struct {
	files.Repository
	attempt chan<- struct{}
	locked  chan<- struct{}
	release <-chan struct{}
}

func (r *gateRepo) WithTx(q database.Querier) files.Repository {
	return &gateRepo{Repository: r.Repository.WithTx(q), attempt: r.attempt, locked: r.locked, release: r.release}
}

func (r *gateRepo) LockOwner(ctx context.Context, id uuid.UUID) error {
	if r.attempt != nil {
		r.attempt <- struct{}{}
	}
	if err := r.Repository.LockOwner(ctx, id); err != nil {
		return err
	}
	if r.locked != nil {
		r.locked <- struct{}{}
		select {
		case <-r.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func TestMoveAndDeleteFolderAreSerialized(t *testing.T) {
	for _, tc := range []struct {
		name, direction, first string
		moveOK, fileActive     bool
	}{
		{"move into first", "into", "move", true, false},
		{"delete before move into", "into", "delete", false, true},
		{"move out first", "out", "move", true, true},
		{"delete before move out", "out", "delete", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			user, token := h.userToken(t, 1<<20)
			folder := h.createFolder(t, token, "folder", "")
			uploadFolder := ""
			if tc.direction == "out" {
				uploadFolder = folder.ID.String()
			}
			status, body := h.upload(t, token, "test.txt", []byte("contents"), uploadFolder)
			require.Equal(t, http.StatusCreated, status, string(body))
			file := decodeJSON[fileJSON](t, body)
			status, body = h.json(t, http.MethodPost, "/api/v1/files/"+file.ID.String()+"/shares", token, nil)
			require.Equal(t, http.StatusCreated, status, string(body))
			share := decodeJSON[struct {
				Token string `json:"token"`
			}](t, body)
			require.NotEmpty(t, share.Token)

			locked, attempt := make(chan struct{}, 1), make(chan struct{}, 1)
			release := make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			base := files.NewPostgresRepository(h.db)
			tx := database.NewTransactor(h.db)
			first := files.NewService(&gateRepo{Repository: base, locked: locked, release: release}, tx, h.store, testMaxUpload, h.log)
			second := files.NewService(&gateRepo{Repository: base, attempt: attempt}, tx, h.store, testMaxUpload, h.log)
			moveSvc, deleteSvc := first, second
			if tc.first == "delete" {
				moveSvc, deleteSvc = second, first
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			moveResult, deleteResult := make(chan error, 1), make(chan error, 1)
			move := func() {
				var destination *uuid.UUID
				if tc.direction == "into" {
					destination = &folder.ID
				}
				_, err := moveSvc.Update(ctx, user.ID, file.ID, files.Update{MoveFolder: true, FolderID: destination})
				moveResult <- err
			}
			remove := func() { deleteResult <- deleteSvc.DeleteFolder(ctx, user.ID, folder.ID) }
			if tc.first == "move" {
				go move()
			} else {
				go remove()
			}
			select {
			case <-locked:
			case <-ctx.Done():
				t.Fatal("first operation did not acquire owner lock")
			}
			if tc.first == "move" {
				go remove()
			} else {
				go move()
			}
			select {
			case <-attempt:
			case <-ctx.Done():
				t.Fatal("second operation did not attempt owner lock")
			}
			unblock()
			moveErr, deleteErr := <-moveResult, <-deleteResult
			require.NoError(t, deleteErr)
			if tc.moveOK {
				require.NoError(t, moveErr)
			} else {
				require.True(t, apperr.IsNotFound(moveErr), "move error: %v", moveErr)
			}

			var active bool
			require.NoError(t, h.db.QueryRowContext(ctx, `SELECT deleted_at IS NULL FROM files WHERE id = $1`, file.ID).Scan(&active))
			require.Equal(t, tc.fileActive, active)
			var invalid int
			require.NoError(t, h.db.QueryRowContext(ctx, `SELECT count(*) FROM files f JOIN folders d ON d.id = f.folder_id WHERE f.owner_id = $1 AND f.deleted_at IS NULL AND d.deleted_at IS NOT NULL`, user.ID).Scan(&invalid))
			require.Zero(t, invalid)
			response := h.call(t, http.MethodGet, "/s/"+share.Token, "", nil, "")
			if tc.fileActive {
				require.Equal(t, http.StatusOK, response.Status)
				require.Equal(t, "contents", string(response.Body))
			} else {
				require.Equal(t, http.StatusNotFound, response.Status)
			}
		})
	}
}
