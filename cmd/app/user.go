package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/config"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/deployment"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/users"
)

func runUser(args []string) error {
	if len(args) != 0 && args[0] == "reset-password" {
		return runResetPassword(args[1:])
	}
	if len(args) != 0 && args[0] == "set-quota" {
		return runSetQuota(args[1:])
	}
	if len(args) == 0 || args[0] != "create" {
		return errors.New("usage: app user <create|reset-password|set-quota> --email x")
	}

	fs := newFlagSet("user create")
	email := fs.String("email", "", "user email")
	password := fs.String("password", "", "password (prefer --password-stdin)")
	passwordStdin := fs.Bool("password-stdin", false, "read the password from stdin")
	quota := fs.Int64("quota-bytes", 0, "quota in bytes (0 = DEFAULT_QUOTA_BYTES)")
	unlimited := fs.Bool("unlimited", false, "create the account with unlimited quota")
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
	if *quota < 0 || (*quota != 0 && *unlimited) {
		return errors.New("choose --quota-bytes with a nonnegative value or --unlimited")
	}
	if *unlimited {
		*quota = resource.UnlimitedQuota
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
	unlock, err := lockUserWrites(cfg)
	if err != nil {
		return err
	}
	defer unlock()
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
	fmt.Printf("created user %s <%s> quota=%s\n", user.ID, user.Email, formatQuota(user.QuotaBytes))
	return nil
}

func runSetQuota(args []string) error {
	const usage = "usage: app user set-quota --email x (--quota-bytes N | --unlimited)"
	fs := newFlagSet("user set-quota")
	email := fs.String("email", "", "user email")
	quota := fs.Int64("quota-bytes", -1, "limited quota in bytes")
	unlimited := fs.Bool("unlimited", false, "remove the byte quota")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var quotaSet bool
	fs.Visit(func(f *flag.Flag) { quotaSet = quotaSet || f.Name == "quota-bytes" })
	if fs.NArg() != 0 || *email == "" || quotaSet == *unlimited || (quotaSet && *quota < 0) {
		return errors.New(usage)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	unlock, err := lockUserWrites(cfg)
	if err != nil {
		return err
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return errors.New("could not connect to the database")
	}
	defer func() { _ = db.Close() }()
	if err := users.SetQuota(ctx, database.NewTransactor(db), *email, *quota); err != nil {
		return err
	}
	fmt.Printf("quota=%s\n", formatQuota(*quota))
	return nil
}

func formatQuota(quota int64) string {
	if quota == resource.UnlimitedQuota {
		return "unlimited"
	}
	return fmt.Sprint(quota)
}

func runResetPassword(args []string) error {
	const usage = "usage: app user reset-password --email x --password-stdin"
	fs := flag.NewFlagSet("user reset-password", flag.ContinueOnError)
	// Flag errors can quote supplied values. Emit only static usage.
	fs.SetOutput(io.Discard)
	email := fs.String("email", "", "user email")
	fromStdin := fs.Bool("password-stdin", false, "read the new password from stdin")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Println(usage)
			return err
		}
		return errors.New(usage)
	}
	if fs.NArg() != 0 || *email == "" || !*fromStdin {
		return errors.New(usage)
	}
	const readLimit = 4096
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, readLimit))
	if err != nil {
		return errors.New("could not read password from stdin")
	}
	if len(raw) == readLimit {
		return errors.New("password input is too long")
	}
	password := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	if strings.ContainsAny(password, "\r\n") {
		return errors.New("provide a single password line")
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	unlock, err := lockUserWrites(cfg)
	if err != nil {
		return err
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return errors.New("could not connect to the database")
	}
	defer func() { _ = db.Close() }()
	svc := users.NewService(users.NewPostgresStore(db), cfg.DefaultQuota)
	if err := svc.ResetPassword(ctx, *email, password); err != nil {
		return err
	}
	fmt.Println("Password reset. Existing sessions were revoked.")
	return nil
}

func lockUserWrites(cfg config.Config) (func(), error) {
	if !cfg.OCI {
		return func() {}, nil
	}
	file, err := deployment.LockWriters(cfg.StorageRoot)
	if err != nil {
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}
