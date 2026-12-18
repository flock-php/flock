package cli

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"flock/internal/api"
	"flock/internal/paths"
)

func newRestartCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "restart",
		Short: "Restart the background daemon and all services",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := load()
			if err != nil {
				return err
			}

			// Flock is on again, also for the daemon the system starts at the next login.
			if err := clearStopped(s.root); err != nil {
				return err
			}

			before, err := s.client().Status(cmd.Context())
			if cmd.Name() == "start" {
				// A daemon that is busy (a request timed out) runs: starting it again would restart it.
				if err == nil {
					cmd.Printf("already running (pid %d)\n", before.PID)
					return nil
				}
				if !errors.Is(err, api.ErrDaemonNotRunning) {
					return err
				}
			}
			if err := restartService(); err != nil {
				return err
			}

			// Wait for a new daemon (different PID) to answer.
			deadline, again := time.Now().Add(20*time.Second), time.Now().Add(2*time.Second)
			for time.Now().Before(deadline) {
				st, err := s.client().Status(cmd.Context())
				if err == nil && st.PID != before.PID {
					cmd.Printf("%sed (pid %d)\n", cmd.Name(), st.PID) // restarted, started
					for _, w := range st.Warnings {
						cmd.Println("warning: " + w)
					}
					return nil
				}
				if err != nil && !errors.Is(err, api.ErrDaemonNotRunning) {
					return err
				}
				// A daemon the system started just before (at login) may have seen Flock stopped and
				// taken itself out of the service manager after this command started it: once more.
				// Not while the service runs: a daemon answers only after its first reload, which can
				// take a while.
				if err != nil && !again.IsZero() && time.Now().After(again) && serviceUnloaded() {
					again = time.Time{}
					if err := restartService(); err != nil {
						return err
					}
				}
				time.Sleep(200 * time.Millisecond)
			}
			return fmt.Errorf("daemon did not come back within 20s — see `flock logs daemon`")
		},
	}
}

// newStartCommand starts the daemon after `flock stop` (restartService also loads it again) and
// leaves a running one alone. Like `flock restart`, it turns Flock on again for the next login too.
func newStartCommand() *cobra.Command {
	cmd := newRestartCommand()
	cmd.Use, cmd.Short = "start", "Start the background daemon and all services after `flock stop`"
	return cmd
}

func newStopCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the background daemon and all services until `flock start`",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := paths.Root()
			if err != nil {
				return err
			}
			// First, so a daemon the service manager starts meanwhile doesn't run either.
			if err := markStopped(root); err != nil {
				return err
			}
			if err := stopDaemon(); err != nil {
				// Flock still runs: it must not count as stopped at its next start or update.
				_ = clearStopped(root)
				return err
			}
			cmd.Println("stopped")
			return nil
		},
	}
}
