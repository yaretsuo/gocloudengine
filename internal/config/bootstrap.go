// Package config loads and validates application and deployment settings.
package config

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// BootstrapSocket is the private Unix socket shared by App and the local gateway.
const BootstrapSocket = "/run/gce/bootstrap/private/setup.sock"

// BootstrapConfig contains only the shared, non-secret local ingress settings.
type BootstrapConfig struct {
	Local   bool
	Address string
}

// LoadBootstrap resolves the configured onboarding mode and loopback address.
func LoadBootstrap() (BootstrapConfig, error) {
	mode := os.Getenv("BOOTSTRAP_MODE")
	if mode == "" {
		mode = "token"
	}
	if mode == "auto" {
		// Use the same ingress contract as OCI App. A public HTTPS origin
		// always defaults to token-only; local on HTTPS is an operator opt-in.
		publicURL := strings.TrimRight(env("PUBLIC_BASE_URL", "http://localhost:8080"), "/")
		trustProxy, err := envBool("TRUST_PROXY")
		if err != nil {
			return BootstrapConfig{}, err
		}
		if err := validatePublicURL(publicURL, false); err != nil {
			return BootstrapConfig{}, err
		}
		tls, err := ociRequiresTLS(publicURL, trustProxy)
		if err != nil {
			return BootstrapConfig{}, err
		}
		mode = "token"
		if !tls {
			mode = "local"
		}
	}
	if mode != "local" && mode != "token" {
		return BootstrapConfig{}, fmt.Errorf("BOOTSTRAP_MODE must be auto, local or token")
	}
	port := os.Getenv("BOOTSTRAP_PORT")
	if port == "" {
		port = "8081"
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1024 || n > 65535 || strconv.Itoa(n) != port {
		return BootstrapConfig{}, fmt.Errorf("BOOTSTRAP_PORT must be a decimal port between 1024 and 65535")
	}
	return BootstrapConfig{Local: mode == "local", Address: net.JoinHostPort("127.0.0.1", port)}, nil
}
