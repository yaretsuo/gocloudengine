package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
)

type trackedHandlers struct {
	next    http.Handler
	mu      sync.Mutex
	closing bool
	wg      sync.WaitGroup
}

func (h *trackedHandlers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	if h.closing {
		h.mu.Unlock()
		httpx.WriteError(w, r, files.UploadUnavailable())
		return
	}
	h.wg.Add(1)
	h.mu.Unlock()
	defer h.wg.Done()
	h.next.ServeHTTP(w, r)
}

// Dependencies are owned by runServe and closed ONLY after this function joins
// all handlers (including bounded independent T3) and background jobs. A stuck
// filesystem syscall can delay joining; forcibly closing shared dependencies
// under a live task would not be a safe substitute.
func serveManaged(ctx context.Context, listener net.Listener, handler http.Handler, connContext func(context.Context, net.Conn) context.Context, jobs []func(context.Context), stopAdmission func(), grace time.Duration, log *slog.Logger) error {
	requests, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	workers, cancelWorkers := context.WithCancel(context.Background())
	defer cancelWorkers()
	h := &trackedHandlers{next: handler}
	server := &http.Server{
		Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute,
		BaseContext: func(net.Listener) context.Context { return requests }, ConnContext: connContext,
	}
	var wg sync.WaitGroup
	for _, job := range jobs {
		wg.Add(1)
		go func(job func(context.Context)) { defer wg.Done(); job(workers) }(job)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-done:
	}
	stopAdmission()
	h.mu.Lock()
	h.closing = true
	h.mu.Unlock()
	cancelWorkers()
	shutdown, stop := context.WithTimeout(context.Background(), grace)
	err := server.Shutdown(shutdown)
	stop()
	if err != nil {
		cancelRequests()
		_ = server.Close()
	}
	h.wg.Wait()
	cancelRequests()
	wg.Wait()
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	log.Info("server and maintenance stopped")
	return errors.Join(serveErr, err)
}
