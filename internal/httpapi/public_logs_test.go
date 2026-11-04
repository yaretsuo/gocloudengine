package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/shares"
	"github.com/yaretsuo/gocloudengine/internal/storage"
)

type logTestShareRepo struct {
	shares.Repository
	target shares.Target
}

func (r logTestShareRepo) ByTokenHash(context.Context, []byte, time.Time) (shares.Target, error) {
	return r.target, nil
}

type logTestFileRepo struct {
	files.Repository
	file files.File
}

func (r logTestFileRepo) FileByID(context.Context, uuid.UUID, uuid.UUID) (files.File, error) {
	return r.file, nil
}

type logTestStorage struct {
	storage.Storage
	panicOnOpen bool
}

func (s logTestStorage) Open(context.Context, string) (io.ReadSeekCloser, int64, error) {
	if s.panicOnOpen {
		panic("storage open panic")
	}
	return nil, 0, errors.New("storage unavailable")
}

func TestPublicDownloadLogsDoNotExposeCapability(t *testing.T) {
	for _, panicOnOpen := range []bool{false, true} {
		name := "storage error"
		if panicOnOpen {
			name = "storage panic"
		}
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			log := slog.New(slog.NewJSONHandler(&logs, nil))
			file := files.File{ID: uuid.New(), OwnerID: uuid.New(), StorageKey: storage.NewKey()}
			fileSvc := files.NewService(logTestFileRepo{file: file}, nil,
				logTestStorage{panicOnOpen: panicOnOpen}, 1024, log)
			shareSvc := shares.NewService(logTestShareRepo{target: shares.Target{
				Share:   shares.Share{FileID: file.ID, ExpiresAt: time.Now().Add(time.Hour)},
				OwnerID: file.OwnerID,
			}}, fileSvc, "https://example.com")
			router := NewRouter(Deps{Log: log, SharesHandler: shares.NewHandler(shareSvc)})

			const token = "private-share-capability-0123456789"
			const requestID = "public-download-test"
			req := httptest.NewRequest(http.MethodGet, "/s/"+token+"?secret=query-secret", nil)
			req.Header.Set("X-Request-ID", requestID)
			req.Header.Set("Authorization", "Bearer header-secret")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusInternalServerError, rec.Code)
			require.Equal(t, requestID, rec.Header().Get("X-Request-ID"))
			require.JSONEq(t, `{"error":{"code":"internal_error","message":"internal error"}}`, rec.Body.String())
			for _, secret := range []string{token, "query-secret", "header-secret"} {
				require.NotContains(t, logs.String(), secret)
			}

			messages := make(map[string]map[string]any)
			for _, line := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n")) {
				var entry map[string]any
				require.NoError(t, json.Unmarshal(line, &entry))
				require.Equal(t, "/s/{token}", entry["route"])
				require.Equal(t, requestID, entry["request_id"])
				require.Equal(t, http.MethodGet, entry["method"])
				require.NotContains(t, entry, "path")
				messages[entry["msg"].(string)] = entry
			}
			require.Contains(t, messages, "request failed")
			require.Contains(t, messages, "request")
			require.Equal(t, float64(500), messages["request"]["status"])
			if panicOnOpen {
				require.Contains(t, messages, "panic recovered")
				require.Equal(t, "storage open panic", messages["panic recovered"]["panic"])
				require.Contains(t, messages["panic recovered"]["stack"], "logTestStorage.Open")
			} else {
				require.Equal(t, "storage unavailable", messages["request failed"]["error"])
			}
		})
	}
}
