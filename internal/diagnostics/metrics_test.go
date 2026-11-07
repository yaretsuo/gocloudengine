package diagnostics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMetricsObserveInflightErrorsAndLatencyWithoutCapabilities(t *testing.T) {
	m := New(nil, t.TempDir())
	started, release := make(chan struct{}), make(chan struct{})
	h := m.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(started); <-release; w.WriteHeader(500) }))
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/s/secret-capability?token=secret", nil))
	}()
	<-started
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(rec.Body.String(), `gce_http_in_flight{kind="download"} 1`) {
		t.Error("missing active download gauge")
	}
	close(release)
	wg.Wait()
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	for _, want := range []string{`gce_http_responses_total{class="5xx"} 1`, "gce_http_duration_seconds_count 1", `gce_http_in_flight{kind="download"} 0`, "gce_storage_stat_ok 1"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(rec.Body.String(), "secret") {
		t.Fatal("metrics exposed request capability")
	}
}

type deadlineResponse struct {
	*httptest.ResponseRecorder
	set bool
}

func (w *deadlineResponse) SetWriteDeadline(time.Time) error { w.set = true; return nil }

func TestMetricsPreserveResponseController(t *testing.T) {
	m := New(nil, t.TempDir())
	w := &deadlineResponse{ResponseRecorder: httptest.NewRecorder()}
	m.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c := http.NewResponseController(w)
		if err := c.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			t.Error(err)
		}
		if err := c.Flush(); err != nil {
			t.Error(err)
		}
	})).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if !w.set || !w.Flushed {
		t.Fatal("middleware broke streaming/deadline capabilities")
	}
}

func TestMetricsCountPanicsAsErrorsAndPreserveRecovery(t *testing.T) {
	m := New(nil, t.TempDir())
	func() {
		defer func() {
			if recover() != "fixture panic" {
				t.Error("panic was swallowed")
			}
		}()
		m.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("fixture panic") })).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	}()
	if m.responses[5].Load() != 1 || m.active[0].Load() != 0 {
		t.Fatal("panic metrics did not record error/release in-flight")
	}
}
