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

	"github.com/yaretsuo/gocloudengine/internal/administration"
	"github.com/yaretsuo/gocloudengine/internal/config"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/deployment"
	"github.com/yaretsuo/gocloudengine/internal/resource"
)

const operatorTimeout = 30 * time.Second

func runUser(args []string) error {
	if len(args) != 0 {
		switch args[0] {
		case "create":
			return runUserCreate(args[1:])
		case "reset-password":
			return runResetPassword(args[1:])
		case "set-quota":
			return runSetQuota(args[1:])
		case "promote-admin":
			return runPromoteAdmin(args[1:])
		case "recover-admin-totp":
			return runRecoverAdminTOTP(args[1:])
		case "status":
			return runUserStatus(args[1:])
		}
	}
	return errors.New("usage: app user <create|reset-password|set-quota|promote-admin|recover-admin-totp|status>")
}

func runUserCreate(args []string) error {
	const usage = "usage: app user create --email x --password-stdin [--quota-bytes N | --unlimited]"
	fs := flag.NewFlagSet("user create", flag.ContinueOnError)
	email := fs.String("email", "", "user email")
	fromStdin := fs.Bool("password-stdin", false, "read the temporary password from stdin")
	quota := fs.Int64("quota-bytes", 0, "quota in bytes (0 = DEFAULT_QUOTA_BYTES)")
	unlimited := fs.Bool("unlimited", false, "create the account with unlimited quota")
	if err := parseUserFlags(fs, args, usage); err != nil {
		return err
	}
	if *email == "" || !*fromStdin || *quota < 0 || (*quota != 0 && *unlimited) {
		return errors.New(usage)
	}
	if *unlimited {
		*quota = resource.UnlimitedQuota
	}
	password, err := readPasswordStdin(os.Stdin)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), operatorTimeout)
	defer cancel()
	return withUserDB(ctx, true, func(svc *administration.Service, cfg config.Config) error {
		account, err := svc.CreateUser(ctx, *email, password, *quota, cfg.DefaultQuota)
		if err != nil {
			return err
		}
		fmt.Printf("Created user %s <%s> quota=%s. Password change required.\n",
			account.ID, account.Email, formatQuota(account.QuotaBytes))
		return nil
	})
}

func runResetPassword(args []string) error {
	const usage = "usage: app user reset-password --email x --password-stdin"
	fs := flag.NewFlagSet("user reset-password", flag.ContinueOnError)
	email := fs.String("email", "", "user email")
	fromStdin := fs.Bool("password-stdin", false, "read the temporary password from stdin")
	if err := parseUserFlags(fs, args, usage); err != nil {
		return err
	}
	if *email == "" || !*fromStdin {
		return errors.New(usage)
	}
	password, err := readPasswordStdin(os.Stdin)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), operatorTimeout)
	defer cancel()
	return withUserDB(ctx, true, func(svc *administration.Service, _ config.Config) error {
		if err := svc.ResetPassword(ctx, *email, password); err != nil {
			return err
		}
		fmt.Println("Password reset. Password change required. Existing sessions were revoked.")
		return nil
	})
}

func runSetQuota(args []string) error {
	const usage = "usage: app user set-quota --email x (--quota-bytes N | --unlimited)"
	fs := flag.NewFlagSet("user set-quota", flag.ContinueOnError)
	email := fs.String("email", "", "user email")
	quota := fs.Int64("quota-bytes", resource.UnlimitedQuota, "limited quota in bytes")
	unlimited := fs.Bool("unlimited", false, "remove the byte quota")
	if err := parseUserFlags(fs, args, usage); err != nil {
		return err
	}
	var quotaSet bool
	fs.Visit(func(f *flag.Flag) { quotaSet = quotaSet || f.Name == "quota-bytes" })
	if *email == "" || quotaSet == *unlimited || (quotaSet && *quota < 0) {
		return errors.New(usage)
	}
	ctx, cancel := context.WithTimeout(context.Background(), operatorTimeout)
	defer cancel()
	return withUserDB(ctx, true, func(svc *administration.Service, _ config.Config) error {
		if err := svc.SetQuota(ctx, *email, *quota); err != nil {
			return err
		}
		fmt.Printf("quota=%s\n", formatQuota(*quota))
		return nil
	})
}

func runPromoteAdmin(args []string) error {
	email, err := userEmail("promote-admin", args)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), operatorTimeout)
	defer cancel()
	return withUserDB(ctx, true, func(svc *administration.Service, _ config.Config) error {
		if err := svc.PromoteAdmin(ctx, email); err != nil {
			return err
		}
		fmt.Println("Administrator access is configured for this account.")
		return nil
	})
}

func runUserStatus(args []string) error {
	fs := flag.NewFlagSet("user status", flag.ContinueOnError)
	if err := parseUserFlags(fs, args, "usage: app user status"); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), operatorTimeout)
	defer cancel()
	return withUserDB(ctx, false, func(svc *administration.Service, cfg config.Config) error {
		message, err := svc.OperatorStatus(ctx, cfg.OCI)
		if err != nil {
			return err
		}
		fmt.Println(message)
		return nil
	})
}

func userEmail(command string, args []string) (string, error) {
	usage := "usage: app user " + command + " --email x"
	fs := flag.NewFlagSet("user "+command, flag.ContinueOnError)
	email := fs.String("email", "", "administrator email")
	if err := parseUserFlags(fs, args, usage); err != nil {
		return "", err
	}
	if *email == "" {
		return "", errors.New(usage)
	}
	return *email, nil
}

func parseUserFlags(fs *flag.FlagSet, args []string, usage string) error {
	// Flag errors and positional arguments may contain attempted secret inputs.
	fs.SetOutput(io.Discard)
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Println(usage)
		return err
	}
	if err != nil || fs.NArg() != 0 {
		return errors.New(usage)
	}
	return nil
}

func readPasswordStdin(in io.Reader) (string, error) {
	const readLimit = 4096
	raw, err := io.ReadAll(io.LimitReader(in, readLimit))
	if err != nil {
		return "", errors.New("could not read password from stdin")
	}
	defer clear(raw)
	if len(raw) == readLimit {
		return "", errors.New("password input is too long")
	}
	password := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	if strings.ContainsAny(password, "\r\n") {
		return "", errors.New("provide a single password line")
	}
	return password, nil
}

func formatQuota(quota int64) string {
	if quota == resource.UnlimitedQuota {
		return "unlimited"
	}
	return fmt.Sprint(quota)
}

func withUserDB(ctx context.Context, write bool, fn func(*administration.Service, config.Config) error) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if write && cfg.OCI {
		lock, err := deployment.LockWriters(cfg.StorageRoot)
		if err != nil {
			return err
		}
		defer func() { _ = lock.Close() }()
	}
	db, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return errors.New("could not connect to the database")
	}
	defer func() { _ = db.Close() }()
	return fn(administration.New(db), cfg)
}
