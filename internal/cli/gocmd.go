package cli

import (
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"

	"github.com/spf13/cobra"

	"flock/internal/golang"
	"flock/internal/rust"
)

func newGoCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "go", Short: "Manage Go and the Laravel CLI, for Laravel for Go apps"}

	install := &cobra.Command{
		Use:   "install",
		Short: "Install the newest Go (go, gofmt) and Laravel CLI, or update them",
		Long: "Flock installs the Laravel CLI by itself and keeps it current, and installs Go when a Laravel for " +
			"Go app first needs it: when `laravel new` makes one, or when one is first served. Go that is " +
			"installed already is used as it is.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := load()
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			return installGo(ctx, s, cmd.OutOrStdout())
		},
	}

	list := &cobra.Command{
		Use:   "list",
		Short: "Show the Go and Laravel CLI the shims run",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := load()
			if err != nil {
				return err
			}
			shims := filepath.Join(s.root, "bin")
			// Someone's own Go is used as it is; the Laravel CLI is always Flock's.
			own := golang.UserTool(os.Getenv("PATH"), shims, "go")
			switch v := rust.Installed(s.root, golang.Toolchain); {
			case own != "":
				cmd.Printf("Go: your own, %s\n", own)
			case v != "":
				cmd.Printf("Go %s\n", v)
			default:
				cmd.Println("Go: not installed (Flock installs it when a Go app first needs it)")
			}
			if v := rust.Installed(s.root, rust.CLI); v != "" {
				cmd.Printf("Laravel CLI %s\n", v)
			} else {
				cmd.Println("Laravel CLI: not installed (Flock installs it when it starts, and when laravel is first run)")
			}
			// Flock's laravel only runs when its shims come first on PATH.
			if first, err := exec.LookPath(rust.CLITool); err == nil && !sameFolder(filepath.Dir(first), shims) {
				cmd.Printf("another laravel comes before Flock's on PATH: %s — put %s first to use Flock's\n", first, shims)
			}
			return nil
		},
	}

	cmd.AddCommand(install, list)
	return cmd
}
