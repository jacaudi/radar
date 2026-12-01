package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
)

// These are set by -ldflags "-X main.version=… -X main.commit=… -X main.date=…".
var (
	version = "development"
	commit  = ""
	date    = ""
)

const (
	exitFailure = 1
	exitUsage   = 2

	groupService = "service"
	groupDev     = "dev"

	// fileMode and dirMode are the permissions of what the developer tools
	// write.
	fileMode = 0o644
	dirMode  = 0o755
)

// usageError is a command line the program does not accept.
type usageError string

func (e usageError) Error() string { return string(e) }

func (usageError) exitCode() int { return exitUsage }

// serveFunc runs the service until ctx ends; tests swap in a fake so the
// command tree is exercised without binding ports.
type serveFunc func(ctx context.Context, lookup func(string) (string, bool), stdout io.Writer) error

func main() { os.Exit(run()) }

// run executes the command line and turns the result into an exit code.
// SIGTERM and SIGINT cancel the context every command runs under.
func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	err := newRootCmd(os.LookupEnv, serveCommand).ExecuteContext(ctx)
	if err != nil {
		if _, werr := fmt.Fprintln(os.Stderr, "radar:", err); werr != nil {
			return exitFailure
		}
	}
	return exitCode(err)
}

// exitCode is 0 for nil, 2 for a usage error, 1 for any other failure.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if ue, ok := errors.AsType[usageError](err); ok {
		return ue.exitCode()
	}
	return exitFailure
}

// noArgs refuses positional arguments as a usage error.
func noArgs(cmd *cobra.Command, args []string) error {
	if err := cobra.NoArgs(cmd, args); err != nil {
		return usageError(err.Error())
	}
	return nil
}

// newRootCmd builds the radar command tree. With no subcommand radar serves,
// which is what the image's ENTRYPOINT runs.
func newRootCmd(lookup func(string) (string, bool), serve serveFunc) *cobra.Command {
	runServe := func(cmd *cobra.Command, _ []string) error {
		return serve(cmd.Context(), lookup, cmd.OutOrStdout())
	}
	root := &cobra.Command{
		Use:   "radar",
		Short: "Serve NEXRAD radar scans as PNG and GeoJSON over HTTP",
		Long: `Radar serves NEXRAD radar scans as PNG and GeoJSON over HTTP, configured
entirely from the environment. With no command it serves, as "radar serve" does.

Exit codes: 0 success, 1 failure, 2 usage error.`,
		Example: `  radar
  PORT=8080 ADMIN_PORT=9090 radar serve
  radar version --json`,
		Args:          noArgs,
		RunE:          runServe,
		SilenceUsage:  true,
		SilenceErrors: true, // run prints the error once
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError(err.Error()) })
	root.AddGroup(
		&cobra.Group{ID: groupService, Title: "Service:"},
		&cobra.Group{ID: groupDev, Title: "Developer tools:"},
	)
	root.AddCommand(inGroup(groupService, newServeCmd(runServe), newHealthcheckCmd(lookup), newVersionCmd())...)
	root.AddCommand(inGroup(groupDev, newPerfCmd(lookup), newFramesCmd(lookup))...)
	return root
}

// inGroup puts cmds in the help group id.
func inGroup(id string, cmds ...*cobra.Command) []*cobra.Command {
	for _, c := range cmds {
		c.GroupID = id
	}
	return cmds
}

func newServeCmd(runServe func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Serve the API and the admin metrics until SIGTERM or SIGINT",
		Long: `Serve the API on PORT and the metrics on ADMIN_PORT until SIGTERM or SIGINT,
then drain and shut down. Configuration comes from the environment only; a blank
or malformed value refuses to start, naming every bad variable at once.`,
		Example: `  radar serve
  PREWARM_TARGETS=KTLX:l2:png radar serve`,
		Args: noArgs,
		RunE: runServe,
	}
}

func newHealthcheckCmd(lookup func(string) (string, bool)) *cobra.Command {
	return &cobra.Command{
		Use:   "healthcheck",
		Short: "Probe the running service's /health and exit 0 when it answers 200",
		Long: `Probe /health on 127.0.0.1:PORT, reading PORT as the service does, and exit 0
for a 200 or 1 for anything else. The image has no shell or curl, so its
HEALTHCHECK runs this command.`,
		Example: `  radar healthcheck
  PORT=8080 radar healthcheck`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := healthcheck(cmd.Context(), lookup); err != nil {
				return fmt.Errorf("healthcheck: %w", err)
			}
			return nil
		},
	}
}

func newVersionCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print the version, or with --json the version, commit and build date",
		Long: `Print the version the binary was built as. With --json print the version,
commit and build date as one JSON object.`,
		Example: `  radar version
  radar version --json`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return printVersion(cmd.OutOrStdout(), versionInfo{Version: version, Commit: commit, Date: date}, asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the version, commit and date as JSON")
	return cmd
}
