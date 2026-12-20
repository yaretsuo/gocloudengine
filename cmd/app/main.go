// Command app is the single binary for the gocloudengine server, migrations,
// user provisioning and maintenance tasks.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
)

// Version is set at build time via -ldflags.
var Version = "dev"

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}

const usage = `gocloudengine

Usage:
  app serve [flags]                 start the HTTP server
  app migrate <up|down|reset|version>  manage database migrations
  app user create --email x --password-stdin [--quota-bytes N | --unlimited]
  app user reset-password --email x --password-stdin
  app user set-quota --email x (--quota-bytes N | --unlimited)
  app user promote-admin --email x
  app user recover-admin-totp --email x
  app user status                   check local administrator bootstrap state
  app fsck [--batch N] [--samples N] [--metadata-only]  read-only audit
  app healthcheck [--ready]          probe local liveness or readiness
  app diagnostics                   print local operational metrics
  app setup-token                   show the pending OCI installation token
  app bootstrap-gateway             forward local bootstrap requests
  app bootstrap-healthcheck         check bootstrap gateway readiness
  app version                       print the build version

Environment is documented in .env.example.
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return errors.New("command is required")
	}
	switch args[0] {
	case "serve":
		return runServe(args[1:])
	case "migrate":
		return runMigrate(args[1:])
	case "user":
		return runUser(args[1:])
	case "fsck":
		return runFsck(args[1:])
	case "healthcheck":
		return runHealthcheck(args[1:])
	case "diagnostics":
		return runDiagnostics(args[1:])
	case "setup-token":
		return runSetupToken(args[1:])
	case "bootstrap-gateway":
		return runBootstrapGateway(args[1:])
	case "bootstrap-healthcheck":
		return runBootstrapHealthcheck(args[1:])
	case "deployment-init":
		return runDeploymentInit(args[1:])
	case "deployment-unpack":
		return runDeploymentUnpack(args[1:])
	case "version":
		fmt.Println(Version)
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("unknown command %q", args[0])
	}
}
