package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/config"
	"github.com/yaretsuo/gocloudengine/internal/web"
	"golang.org/x/sys/unix"
)

const (
	gatewayHealthFile      = "/run/gce/gateway-health/state"
	gatewayInactive        = "inactive"
	gatewayPending         = "pending:"
	gatewayProbePath       = "/static/js/theme-init.js"
	gatewayProofHeader     = "X-GCE-Bootstrap-Gateway"
	gatewayChallengeHeader = "X-GCE-Bootstrap-Challenge"
)

func gatewayResponseProof(key, challenge string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(challenge))
	return hex.EncodeToString(mac.Sum(nil))
}

func clearGatewayHealth(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func writeGatewayHealth(path, state string) (resultErr error) {
	// This container-private tmpfs is cleared when Docker stops the container.
	// Publish a complete mode-0600 file atomically, without following an
	// existing destination symlink.
	file, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return err
	}
	defer func() {
		if err := os.Remove(file.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
			resultErr = errors.Join(resultErr, err)
		}
	}()
	_, err = file.WriteString(state)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func readGatewayHealth(path string) (data []byte, resultErr error) {
	// The production path is fixed in a private tmpfs. Refuse symlinks,
	// nonregular files, foreign owners and oversized state even there.
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0) // #nosec G304 -- fixed gateway state path, no symlink traversal at the file.
	if err != nil {
		return nil, err
	}
	defer func() {
		resultErr = errors.Join(resultErr, file.Close())
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !ownedByCurrent(info) {
		return nil, errors.New("invalid bootstrap gateway state file")
	}
	const maxStateBytes = 256
	data, err = io.ReadAll(io.LimitReader(file, maxStateBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxStateBytes {
		return nil, errors.New("invalid bootstrap gateway state length")
	}
	return data, nil
}

func probeBootstrapStatus(ctx context.Context, client *http.Client, address string) int {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+web.BootstrapStatusPath, nil)
	if err != nil {
		return 0
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0
	}
	if err := resp.Body.Close(); err != nil {
		return 0
	}
	return resp.StatusCode
}

func runBootstrapHealthcheck(args []string) error {
	if len(args) != 0 {
		return errors.New("bootstrap-healthcheck takes no arguments")
	}
	cfg, err := config.LoadBootstrap()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	return checkBootstrapGateway(ctx, cfg, config.BootstrapSocket, gatewayHealthFile)
}

func checkBootstrapGateway(ctx context.Context, cfg config.BootstrapConfig, socket, healthFile string) error {
	unready := errors.New("bootstrap gateway not ready")
	data, err := readGatewayHealth(healthFile)
	if err != nil {
		return unready
	}
	state := string(data)
	if !cfg.Local {
		if state == gatewayInactive {
			return nil
		}
		return unready
	}
	transport := bootstrapTransport(socket)
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 4 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	switch probeBootstrapStatus(ctx, client, cfg.Address) {
	case http.StatusGone:
		if state == gatewayInactive {
			return nil
		}
	case http.StatusNoContent:
		proof, ok := strings.CutPrefix(state, gatewayPending)
		if !ok || proof == "" {
			return unready
		}
		// A successful TCP response alone cannot identify our listener. The
		// live gateway answers a challenge using its per-bind key on an
		// existing static route. The key stays in the gateway's private tmpfs.
		tcp := &http.Transport{DisableKeepAlives: true}
		defer tcp.CloseIdleConnections()
		client.Transport = tcp
		client.Timeout = 2 * time.Second
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, "http://"+cfg.Address+gatewayProbePath, nil)
		if err != nil {
			return unready
		}
		challenge := rand.Text()
		req.Header.Set(gatewayChallengeHeader, challenge)
		resp, err := client.Do(req)
		if err != nil {
			return unready
		}
		if err := resp.Body.Close(); err != nil {
			return unready
		}
		if resp.StatusCode == http.StatusNoContent && hmac.Equal([]byte(resp.Header.Get(gatewayProofHeader)), []byte(gatewayResponseProof(proof, challenge))) {
			return nil
		}
	}
	return unready
}
