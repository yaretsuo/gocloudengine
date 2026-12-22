package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/config"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/deployment"
)

func runDeploymentInit(args []string) error {
	if len(args) != 0 {
		return errors.New("deployment-init takes no arguments")
	}
	return deployment.InitSecrets()
}

func runDeploymentUnpack(args []string) error {
	if len(args) != 2 || (args[0] != "bundle" && args[0] != "storage") {
		return errors.New("usage: app deployment-unpack <bundle|storage> destination")
	}
	return deployment.Unpack(os.Stdin, args[1], args[0] == "bundle")
}

var errInitialized = errors.New("installation is complete")

func runSetupToken(args []string) (err error) {
	if len(args) != 0 {
		return errors.New("setup-token takes no arguments")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if !cfg.OCI {
		return errors.New("setup-token requires the OCI deployment")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	db, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	pending, err := administration.InstallationPending(ctx, db)
	if err != nil {
		return err
	}
	if !pending {
		return errInitialized
	}
	token, err := os.ReadFile("/run/gce/setup/private/token")
	if err != nil {
		return err
	}
	digest := sha256.Sum256(token)
	if hex.EncodeToString(digest[:]) != cfg.SetupTokenHash {
		return errors.New("setup token digest does not match")
	}
	fmt.Printf(`GoCloudEngine
Lightweight. Smooth. Private.

Initial administrator setup

Setup URL: %s/setup
Setup token: %s

Open the setup URL in your browser
to create your administrator account.

The token becomes invalid after successful setup.
`, cfg.PublicURL, token)
	return nil
}
