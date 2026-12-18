package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"flock/internal/api"
	"flock/internal/apps"
	"flock/internal/project"
)

func newAppCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "app",
		Short: "Create applications from templates (Laravel, WordPress)",
	}
	cmd.AddCommand(newAppCreateCommand())
	return cmd
}

func newAppCreateCommand() *cobra.Command {
	var template, dbService, phpVersion string
	var secure bool

	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create an application from a template and link it as a Flock site",
		Long: "Creates a new project directory from a template and links it as a Flock site.\n" +
			"The templates are " + strings.Join(apps.Keys(), ", ") + ". Existing folders, sites and proxies\n" +
			"are never replaced. The daemon creates the app: Ctrl+C cancels it.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			parentDir, err := filepath.Abs(".")
			if err != nil {
				return err
			}
			s, err := load()
			if err != nil {
				return err
			}
			client := s.client()

			job, err := client.CreateApp(cmd.Context(), api.AppCreate{
				Name: args[0], ParentDir: parentDir, Template: template,
				DBService: dbService, PHP: phpVersion, Secured: secure,
			})
			if errors.Is(err, api.ErrDaemonNotRunning) {
				return errors.New("the daemon isn't running, and it creates the app — start it with `flock restart`")
			}
			if err != nil {
				return err
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			job, err = followApp(ctx, cmd.ErrOrStderr(), client, job)
			if err != nil {
				return err
			}

			if job.Database != "" {
				cmd.Printf("database %s ready in %s\n", job.Name, job.Database)
			}
			if job.Configured != "" {
				cmd.Printf("configured %s\n", job.Configured)
			}
			// The site as the daemon saved it.
			if s, err = load(); err != nil {
				return err
			}
			site, ok := s.cfg.FindSite(job.Name)
			if !ok {
				return fmt.Errorf("created %s, but its site %s is gone", job.Path, job.Name)
			}
			scheme := "http"
			if site.Secured {
				scheme = "https"
			}
			cmd.Printf("created %s → %s://%s\n", site.Path, scheme, s.cfg.Domain(site))
			if r := project.RootFor(&site); r.State != "" {
				printRoot(cmd, site.Name, site.Path, r)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&template, "template", apps.Default, "what to create: "+strings.Join(apps.Keys(), ", "))
	cmd.Flags().StringVar(&dbService, "db-service", "", "database service of a template that takes one (wordpress: mysql or mariadb; default: the first that runs)")
	cmd.Flags().StringVar(&phpVersion, "php", "", "PHP version of a PHP site (default: the global default)")
	cmd.Flags().BoolVar(&secure, "secure", false, "serve over HTTPS")
	return cmd
}

// followApp names each step of a creation as it starts until the creation ends, and returns it as
// it ended. A creation that is interrupted is cancelled in the daemon, which removes what it made.
func followApp(ctx context.Context, out io.Writer, client *api.Client, job api.AppJob) (api.AppJob, error) {
	step := ""
	for {
		if job.Step != "" && job.Step != step {
			step = job.Step
			fmt.Fprintln(out, step+"…")
		}
		switch job.State {
		case apps.StateDone:
			return job, nil
		case apps.StateFailed:
			if job.Output != "" && !strings.Contains(job.Error, job.Output) {
				fmt.Fprintln(out, job.Output)
			}
			return job, fmt.Errorf("creating %s failed: %s", job.Name, job.Error)
		}
		select {
		case <-ctx.Done():
			// The caller's context is done: the cancellation gets a moment of its own.
			cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if err := client.CancelApp(cancelCtx, job.Name); err != nil {
				return job, fmt.Errorf("interrupted, but the daemon goes on creating %s: %w", job.Name, err)
			}
			return job, fmt.Errorf("cancelled: %s isn't created", job.Name)
		case <-time.After(300 * time.Millisecond):
		}
		next, err := client.AppJob(ctx, job.Name)
		if err != nil {
			if ctx.Err() != nil {
				continue // cancelled meanwhile: handled above
			}
			return job, err
		}
		job = next
	}
}
