package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

type keyAdmissionWriter struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (w *keyAdmissionWriter) SetReadDeadline(t time.Time) error { w.deadline = t; return nil }

func TestPersonalKeyRejectedBodyDeadline(t *testing.T) {
	router := chi.NewRouter()
	router.Use(GuardKeyBodies, PersonalKeys(router, nil))
	router.Post("/api/v1/files", func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected admission") })
	for _, path := range []string{"/api/v1/files", "/api/v1/me/api-keys"} {
		t.Run(path, func(t *testing.T) {
			r := httptest.NewRequest("POST", path, strings.NewReader("unread"))
			r.Header.Set("Authorization", "Bearer gce_pat_invalid")
			w := &keyAdmissionWriter{ResponseRecorder: httptest.NewRecorder()}
			router.ServeHTTP(w, r)
			require.Contains(t, []int{401, 403}, w.Code)
			require.False(t, w.deadline.IsZero(), "unread HTTP/1 body must have a deadline")
			require.WithinDuration(t, time.Now(), w.deadline, 20*time.Second)
		})
	}
}
