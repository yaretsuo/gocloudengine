package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/config"
	"github.com/yaretsuo/gocloudengine/internal/web"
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

func writeGatewayHealth(path, state string) error {
	// This container-private tmpfs is cleared when Docker stops the container.
	// A partial read during a transition fails the exact readiness checks.
	return os.WriteFile(path, []byte(state), 0600)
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
	defer resp.Body.Close()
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
	data, err := os.ReadFile(healthFile)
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
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNoContent && hmac.Equal([]byte(resp.Header.Get(gatewayProofHeader)), []byte(gatewayResponseProof(proof, challenge))) {
			return nil
		}
	}
	return unready
}
