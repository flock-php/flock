package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"flock/internal/config"
	"flock/internal/project"
	"flock/internal/sitetype"
)

// siteArg resolves the site a command targets: the named one, or the one containing the working directory.
func siteArg(s *state, args []string) (config.Site, error) {
	if len(args) > 0 {
		site, ok := s.cfg.FindSite(args[0])
		if !ok {
			return config.Site{}, fmt.Errorf("no site named %q", args[0])
		}
		return site, nil
	}

	cwd, err := os.Getwd()
	if err != nil {
		return config.Site{}, err
	}
	site, ok := s.cfg.SiteForDir(cwd)
	if !ok {
		return config.Site{}, fmt.Errorf("%s is not a Flock site — run `flock link` first", cwd)
	}
	return site, nil
}

func newLinkCommand() *cobra.Command {
	var phpVersion, domain string
	var secure bool
	worktrees := true

	cmd := &cobra.Command{
		Use:   "link [name]",
		Short: "Serve the current directory as <name>.test (defaults to the directory name)",
		Long: `Serve the current directory as <name>.test (defaults to the directory name).

--domain serves it as a domain of more labels, and names the site after it:

  flock link --domain filament.ui-playground     filament.ui-playground.test, site filament-ui-playground`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := load()
			if err != nil {
				return err
			}

			cwd, err := os.Getwd()
			if err != nil {
				return err
			}

			name := config.SiteName(filepath.Base(cwd))
			if len(args) > 0 {
				name = config.SiteName(args[0])
			}
			if !config.ValidSiteName(name) {
				if len(args) > 0 {
					return fmt.Errorf("%q can't be a site name: a site name is 1-63 characters of a-z, 0-9 and inner hyphens", args[0])
				}
				return fmt.Errorf("%q can't be made into a site name — pass one: `flock link <name>`", filepath.Base(cwd))
			}

			site := config.Site{Name: name, Path: cwd, PHP: phpVersion, Secured: secure, NoWorktrees: !worktrees}
			if domain != "" {
				if len(args) > 0 {
					return fmt.Errorf("give a name or --domain, not both: the domain names the site")
				}
				if err := s.cfg.SetDomain(&site, domain); err != nil {
					return err
				}
			}
			if existing, ok := s.cfg.FindSite(site.Name); ok && !existing.Parked {
				site.Node, site.Domains = existing.Node, existing.Domains
				if domain == "" {
					site.Domain = existing.Domain
				}
				if existing.Path == cwd {
					site.Type = existing.Type // another folder gets the type it suggests
				}
				if existing.Path == cwd {
					site.Root = existing.Root // relative to the project, so only for the same folder
				}
				if phpVersion == "" {
					site.PHP = existing.PHP
				}
				if !cmd.Flags().Changed("secure") {
					site.Secured = existing.Secured
				}
				if !cmd.Flags().Changed("worktrees") {
					site.NoWorktrees = existing.NoWorktrees
				}
			}
			if err := s.cfg.Upsert(site); err != nil {
				return err
			}

			if err := s.commit(cmd.Context(), cmd.ErrOrStderr()); err != nil {
				return err
			}

			scheme := "http"
			if site.Secured {
				scheme = "https"
			}
			cmd.Printf("linked %s → %s://%s\n", cwd, scheme, s.cfg.Domain(site))
			stored, _ := s.cfg.FindSite(site.Name)
			if dev, ok := sitetype.Dev(stored.Kind()); ok {
				cmd.Printf("%s is a %s: Flock starts its dev server (%s) on the first visit\n", site.Name, dev.App(), dev.Runs())
			} else if r := project.RootFor(&site); r.State != "" {
				printRoot(cmd, site.Name, site.Path, r)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&phpVersion, "php", "", "PHP version for this site (default: the global default)")
	cmd.Flags().BoolVar(&secure, "secure", false, "serve over HTTPS")
	cmd.Flags().StringVar(&domain, "domain", "", "serve the site as this domain, e.g. filament.ui-playground (the .test is optional)")
	cmd.Flags().BoolVar(&worktrees, "worktrees", true, "automatically discover and serve git worktrees of this site (use --worktrees=false to opt out)")

	return cmd
}

func newUnlinkCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "unlink [name]",
		Short: "Stop serving a linked site",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := load()
			if err != nil {
				return err
			}

			site, err := siteArg(s, args)
			if err != nil {
				return err
			}
			if site.IsWorktree() {
				return fmt.Errorf("%s is a git worktree of %s; it stops being served when you remove it with `git worktree remove`", site.Name, site.Parent)
			}
			if !s.cfg.Remove(site.Name) {
				return fmt.Errorf("%s is served from a parked directory; use `flock unpark` on the parent instead", site.Name)
			}

			if err := s.commit(cmd.Context(), cmd.ErrOrStderr()); err != nil {
				return err
			}
			cmd.Printf("unlinked %s\n", site.Name)
			return nil
		},
	}
}

func newParkCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "park [dir]",
		Short: "Serve every subdirectory of dir (default: current directory) as <subdir>.test",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := load()
			if err != nil {
				return err
			}

			dir, err := dirArg(args)
			if err != nil {
				return err
			}
			if !slices.Contains(s.cfg.Parked, dir) {
				s.cfg.Parked = append(s.cfg.Parked, dir)
			}

			if err := s.commit(cmd.Context(), cmd.ErrOrStderr()); err != nil {
				return err
			}
			cmd.Printf("parked %s\n", dir)
			return nil
		},
	}
}

func newUnparkCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "unpark [dir]",
		Aliases: []string{"forget"},
		Short:   "Stop serving a parked directory",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := load()
			if err != nil {
				return err
			}

			dir, err := dirArg(args)
			if err != nil {
				return err
			}
			i := slices.Index(s.cfg.Parked, dir)
			if i < 0 {
				return fmt.Errorf("%s is not parked", dir)
			}
			s.cfg.Parked = slices.Delete(s.cfg.Parked, i, i+1)

			if err := s.commit(cmd.Context(), cmd.ErrOrStderr()); err != nil {
				return err
			}
			cmd.Printf("forgot %s\n", dir)
			return nil
		},
	}
}

// envValue reads one KEY=value from a .env file, without quotes; "" when absent.
func envValue(path, key string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.TrimSpace(k) == key {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

func dirArg(args []string) (string, error) {
	dir := "."
	if len(args) > 0 {
		dir = args[0]
	}
	return filepath.Abs(dir)
}

// newSecureCommand builds `secure` (on=true) and `unsecure` (on=false).
func newSecureCommand(on bool) *cobra.Command {
	use, short := "secure [name]", "Serve a site over HTTPS with a locally trusted certificate"
	if !on {
		use, short = "unsecure [name]", "Serve a site over plain HTTP"
	}

	return &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := load()
			if err != nil {
				return err
			}

			if len(args) > 0 {
				if p, ok := s.cfg.FindProxy(args[0]); ok {
					p.Secured = on
					if err := s.cfg.UpsertProxy(p); err != nil {
						return err
					}
					if err := s.commit(cmd.Context(), cmd.ErrOrStderr()); err != nil {
						return err
					}
					cmd.Printf("%s → %s\n", p.Name, proxyURL(s.cfg, p))
					return nil
				}
			}

			site, err := siteArg(s, args)
			if err != nil {
				return err
			}
			// Parked sites become linked so the setting can be stored.
			site.Secured = on
			site.Parked = false
			if err := s.cfg.Upsert(site); err != nil {
				return err
			}

			if err := s.commit(cmd.Context(), cmd.ErrOrStderr()); err != nil {
				return err
			}

			scheme := "http"
			if on {
				scheme = "https"
			}
			url := scheme + "://" + s.cfg.Domain(site)
			cmd.Printf("%s → %s\n", site.Name, url)
			// A Rust or Go app is given its address by Flock, whatever its .env says.
			if appURL := envValue(filepath.Join(site.Path, ".env"), "APP_URL"); appURL != "" && appURL != url && !sitetype.SetsAppURL(site.Kind()) {
				cmd.Printf("hint: set APP_URL=%s in .env (it is %s) — Laravel's URLs and Vite's HTTPS dev server use it\n", url, appURL)
			}
			return nil
		},
	}
}
