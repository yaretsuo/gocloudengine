package upload

import (
	"bufio"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestResourceRejectionDoesNotDrainSlowHTTP1Body(t *testing.T) {
	l := resource.Defaults()
	l.Uploads = 1
	l.UploadsPerUser = 1
	l.StagingBytes = 100
	l.MinFreeBytes = 0
	l.MinFreeInodes = 0
	b, err := resource.NewUploadBudget(l, 100, func() (resource.Capacity, error) { return resource.Capacity{Bytes: 1 << 30}, nil })
	require.NoError(t, err)
	release, err := b.Acquire(t.Context(), "active")
	require.NoError(t, err)
	defer release()
	p := &Pipeline{resources: b}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := p.UploadHTTP(w, r, uuid.New(), nil)
		httpx.WriteError(w, r, err)
	}))
	defer s.Close()
	conn, err := net.Dial("tcp", s.Listener.Addr().String())
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(2*time.Second)))
	_, err = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: 1024\r\n\r\nx")
	require.NoError(t, err)
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err, "rejected upload retained connection while draining input")
	defer res.Body.Close()
	require.Equal(t, http.StatusServiceUnavailable, res.StatusCode)
	require.True(t, res.Close)
}
