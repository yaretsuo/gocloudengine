package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/config"
	"github.com/yaretsuo/gocloudengine/internal/web"
	"golang.org/x/sys/unix"
)

func runBootstrapGateway(args []string) error {
	if len(args) != 0 {
		return errors.New("bootstrap-gateway takes no arguments")
	}
	cfg, err := config.LoadBootstrap()
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return bootstrapGateway(ctx, cfg, config.BootstrapSocket, gatewayHealthFile)
}

func listenBootstrapLoopback(ctx context.Context, address string) (net.Listener, error) {
	lc := net.ListenConfig{Control: func(_, _ string, raw syscall.RawConn) error {
		var optErr error
		err := raw.Control(func(fd uintptr) {
			optErr = unix.SetsockoptString(int(fd), unix.SOL_SOCKET, unix.SO_BINDTODEVICE, "lo")
		})
		return errors.Join(err, optErr)
	}}
	return lc.Listen(ctx, "tcp4", address)
}

func bootstrapTransport(socket string) *http.Transport {
	return &http.Transport{
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: 12 * time.Second,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dir, err := os.Lstat(filepath.Dir(socket))
			if err != nil || !dir.IsDir() || dir.Mode().Perm() != 0700 || !ownedByCurrent(dir) {
				return nil, errors.New("invalid bootstrap socket directory")
			}
			info, err := os.Lstat(socket)
			if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0600 || !ownedByCurrent(info) {
				return nil, errors.New("invalid bootstrap socket")
			}
			conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", socket)
			if err != nil {
				return nil, err
			}
			peer := unixPeerCredentials(conn)
			if peer == nil || !currentIdentity(peer.Uid, peer.Gid) {
				return nil, errors.Join(errors.New("unexpected bootstrap socket peer"), conn.Close())
			}
			return conn, nil
		},
	}
}

func bootstrapForwarder(address string, transport *http.Transport, proof string) http.Handler {
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(&url.URL{Scheme: "http", Host: address})
			r.Out.Host = address
			r.Out.Header.Del("X-Real-IP")
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			// The upstream address and route are fixed. Log only the error type
			// so transport failures cannot log request headers or body contents.
			var errno syscall.Errno
			if errors.As(err, &errno) {
				fmt.Fprintf(os.Stderr, "bootstrap forwarding failed (%T, errno=%d)\n", err, errno)
			} else {
				fmt.Fprintf(os.Stderr, "bootstrap forwarding failed (%T)\n", err)
			}
			http.Error(w, "Bootstrap temporarily unavailable", http.StatusServiceUnavailable)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		if r.Host != address || r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.RawPath != "" || r.URL.IsAbs() {
			http.Error(w, "Unexpected bootstrap request", http.StatusMisdirectedRequest)
			return
		}
		if !web.BootstrapRoute(r.Method, r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodHead && r.URL.Path == gatewayProbePath && r.Header.Get(gatewayChallengeHeader) != "" {
			w.Header().Set(gatewayProofHeader, gatewayResponseProof(proof, r.Header.Get(gatewayChallengeHeader)))
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, 8192)
		}
		proxy.ServeHTTP(w, r)
	})
}

// The private status route is authoritative. A failed probe never opens the
// listener. Once the marker is complete, drain admitted HTTP requests and
// keep the service inactive so Compose --wait works on subsequent starts.
func bootstrapGateway(ctx context.Context, cfg config.BootstrapConfig, socket, healthFile string) (resultErr error) {
	if err := clearGatewayHealth(healthFile); err != nil {
		return err
	}
	defer func() {
		resultErr = errors.Join(resultErr, clearGatewayHealth(healthFile))
	}()
	if !cfg.Local {
		if err := writeGatewayHealth(healthFile, gatewayInactive); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	}
	transport := bootstrapTransport(socket)
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 4 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var server *http.Server
	var served <-chan error
	bindFailed := false
	stop := func() error {
		if server == nil {
			return nil
		}
		shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err := server.Shutdown(shutdown)
		cancel()
		if err != nil {
			err = errors.Join(err, server.Close())
		}
		serveErr := <-served
		server, served = nil, nil
		if errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil // Shutdown deliberately terminates Serve.
		}
		return errors.Join(err, serveErr)
	}
	defer func() {
		resultErr = errors.Join(resultErr, stop())
	}()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		status := probeBootstrapStatus(ctx, client, cfg.Address)
		switch status {
		case http.StatusGone:
			if err := stop(); err != nil {
				return err
			}
			if err := writeGatewayHealth(healthFile, gatewayInactive); err != nil {
				return err
			}
			<-ctx.Done()
			return nil
		case http.StatusNoContent:
			if server == nil {
				listener, err := listenBootstrapLoopback(ctx, cfg.Address)
				if err != nil {
					if !bindFailed {
						fmt.Fprintln(os.Stderr, "bootstrap loopback unavailable; retrying bind")
						bindFailed = true
					}
					break
				}
				bindFailed = false
				proof := rand.Text()
				server = &http.Server{Handler: bootstrapForwarder(cfg.Address, transport, proof),
					ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 8 * time.Second,
					WriteTimeout: 20 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 16 << 10}
				done := make(chan error, 1)
				served = done
				go func(s *http.Server) { done <- s.Serve(listener) }(server)
				if err := writeGatewayHealth(healthFile, gatewayPending+proof); err != nil {
					return err
				}
			}
		default:
			if err := clearGatewayHealth(healthFile); err != nil {
				return err
			}
			if err := stop(); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-served:
			err = errors.Join(err, server.Close())
			server, served = nil, nil
			return err
		case <-ticker.C:
		}
	}
}
