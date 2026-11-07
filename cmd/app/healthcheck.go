package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

// runHealthcheck probes the local server. It exists because the distroless
// runtime image has no curl or wget for Docker/compose healthchecks.
func runHealthcheck(args []string) error {
	fs := newFlagSet("healthcheck")
	ready := fs.Bool("ready", false, "probe readiness instead of liveness")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("healthcheck: unexpected arguments: %v", fs.Args())
	}
	path := "/healthz"
	if *ready {
		path = "/readyz"
	}
	return probeLocal(path, false)
}

func runDiagnostics(args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("diagnostics takes no arguments")
	}
	return probeLocal("/metrics", true)
}

func probeLocal(path string, printBody bool) error {
	addr := os.Getenv("APP_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		host, port = "", "8080"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}

	client := &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + path)
	if err != nil {
		return fmt.Errorf("healthcheck request: %w", err)
	}
	defer resp.Body.Close()
	out := io.Writer(io.Discard)
	if printBody {
		out = os.Stdout
	}
	_, _ = io.Copy(out, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck: unexpected status %d", resp.StatusCode)
	}
	return nil
}
