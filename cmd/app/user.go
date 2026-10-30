package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/config"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

func runUser(args []string) error {
	if len(args) == 0 || args[0] != "create" {
		return errors.New("usage: app user create --email x --password y [--quota-bytes N]")
	}

	fs := newFlagSet("user create")
	email := fs.String("email", "", "user email")
	password := fs.String("password", "", "password (prefer --password-stdin)")
	passwordStdin := fs.Bool("password-stdin", false, "read the password from stdin")
	quota := fs.Int64("quota-bytes", 0, "quota in bytes (0 = DEFAULT_QUOTA_BYTES)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("user create: unexpected arguments: %v", fs.Args())
	}
	if *email == "" {
		return errors.New("--email is required")
	}
	if *password != "" && *passwordStdin {
		return errors.New("use either --password or --password-stdin, not both")
	}

	pass := *password
	if *passwordStdin {
		b, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
		if err != nil {
			return fmt.Errorf("read password: %w", err)
		}
		pass = strings.TrimRight(string(b), "\r\n")
	}
	if pass == "" {
		return errors.New("a password is required (use --password or --password-stdin)")
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	db, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	svc := users.NewService(users.NewPostgresStore(db), cfg.DefaultQuota)
	user, err := svc.Create(ctx, *email, pass, *quota)
	if err != nil {
		return err
	}
	fmt.Printf("created user %s <%s> quota=%d\n", user.ID, user.Email, user.QuotaBytes)
	return nil
}
