package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"flock/internal/certs"
	"flock/internal/download"
	"flock/internal/node"
	"flock/internal/php"
)

// composerURL is a var so tests can point ensureComposer at a local server.
var composerURL = "https://getcomposer.org/download/latest-stable/composer.phar"

func newInstallCommand() *cobra.Command {
	var skipPrivileged, privilegedOnly, ignoreConflicts bool

	cmd := &cobra.Command{
		Use:   "install",
		Short: "Set Flock up: shims on PATH, background daemon, .test DNS and trusted HTTPS (asks for your password once)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := load()
			if err != nil {
				return err
			}

			// Another local environment on Flock's ports would leave it half working. Only the first
			// install checks: an update runs this command too, and the daemon reports busy ports.
			if !serviceInstalled() && !privilegedOnly && !ignoreConflicts {
				if found := findConflicts(s); len(found) > 0 {
					return conflictsError(found)
				}
			}

			// Until the first install gets through its privileged steps, Flock isn't set up: the apps
			// take a registered daemon for a finished setup (Installation.isSetUp, IsSetUp). Read
			// before those steps, which register the daemon on Linux.
			firstInstall := !serviceInstalled()

			// With privilegedFirst, the steps that need an administrator come before anything is
			// replaced: declining them leaves the installed version as it was.
			var ca *certs.CA
			if privilegedFirst {
				if ca, err = ensureCA(cmd, s); err != nil {
					return err
				}
				if !skipPrivileged {
					if err := ensurePrivileged(cmd, s, "", ca); err != nil {
						return err
					}
				}
				if privilegedOnly {
					return nil
				}
			}

			// Linux: a beta's package put the repository on its beta suite; the channel follows.
			adoptRepoChannel(s.cfg)
			if err := s.cfg.Save(s.root); err != nil {
				return err
			}

			bin, err := installBinary(s.root)
			if err != nil {
				return fmt.Errorf("install flock binary: %w", err)
			}
			if err := installHelperBinary(bin); err != nil {
				return fmt.Errorf("install flock binary: %w", err)
			}
			cmd.Printf("✓ flock binary → %s\n", bin)

			if err := writeShims(s.root, bin); err != nil {
				return fmt.Errorf("write shims: %w", err)
			}
			cmd.Printf("✓ shims for %s\n", strings.Join(tools, ", "))

			if err := ensureComposer(cmd.Context(), s.root); err != nil {
				return fmt.Errorf("download composer: %w", err)
			}
			cmd.Println("✓ composer")

			if !privilegedFirst {
				if ca, err = ensureCA(cmd, s); err != nil {
					return err
				}
			}

			// Flock's shims first, then the commands of the default Node.js version's global packages.
			if err := addToShellPath(filepath.Join(s.root, "bin"), node.GlobalBin(node.CurrentGlobalDir(s.root))); err != nil {
				cmd.Printf("! could not update your shell profile: %v\n", err)
			}

			if firstInstall {
				// A setup turns Flock on; an update leaves a stopped Flock stopped.
				if err := clearStopped(s.root); err != nil {
					return err
				}
			}
			if err := installService(s.root, bin); err != nil {
				return fmt.Errorf("install background service: %w", err)
			}
			if isStopped(s.root) {
				cmd.Println("✓ daemon is installed; Flock is stopped — `flock start` starts it")
			} else {
				// Not at login by itself: the Flock app starts it then, when it opens at login.
				cmd.Println("✓ daemon runs in the background until `flock stop`")
			}

			if skipPrivileged || privilegedFirst {
				return nil
			}
			if err := ensurePrivileged(cmd, s, bin, ca); err != nil {
				if firstInstall {
					_ = uninstallService()
				}
				return err
			}
			// The daemon started before the privileged steps and still reports what was missing
			// then (e.g. the hosts helper); have it check again now instead of on its next retry.
			_, _ = s.client().Reload(cmd.Context())
			return nil
		},
	}

	cmd.Flags().BoolVar(&skipPrivileged, "skip-privileged", false, "skip the steps that need an administrator password")
	cmd.Flags().BoolVar(&ignoreConflicts, "ignore-conflicts", false, "set up even when other programs use Flock's ports (see `flock conflicts`)")
	if privilegedFirst {
		// The installer checks these before it replaces the app (see windows/installer/Flock.iss).
		cmd.Flags().BoolVar(&privilegedOnly, "privileged-only", false, "only the steps that need an administrator")
		_ = cmd.Flags().MarkHidden("privileged-only")
	}
	return cmd
}

// ensureCA creates Flock's certificate authority unless it exists.
func ensureCA(cmd *cobra.Command, s *state) (*certs.CA, error) {
	ca, err := certs.Ensure(filepath.Join(s.root, "certs"), s.cfg.TLD)
	if err != nil {
		return nil, err
	}
	cmd.Printf("✓ local certificate authority (%s)\n", ca.Fingerprint())
	return ca, nil
}

// installBinary copies the running flock executable to <root>/bin so the shims and the service
// keep working when the original moves (e.g. a rebuilt dev binary). The one from the Linux
// package is linked instead (linkPackaged).
func installBinary(root string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return "", err
	}

	dst := filepath.Join(root, "bin", exeName("flock"))
	if self == dst {
		return dst, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	if linked, err := linkPackaged(self, dst); linked || err != nil {
		return dst, err
	}

	data, err := os.ReadFile(self)
	if err != nil {
		return "", err
	}
	// Write then rename: replacing a running binary in place would crash it.
	return dst, replaceExecutable(dst, data)
}

// replaceExecutable writes data to path via a temporary file and a rename. Windows refuses to
// replace an executable that is running (e.g. a shim or the daemon), but lets it be renamed, so
// the running one is moved aside first; leftovers are removed on the next install.
func replaceExecutable(path string, data []byte) error {
	if old, _ := filepath.Glob(path + ".old*"); len(old) > 0 {
		for _, o := range old {
			_ = os.Remove(o)
		}
	}

	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, 0o755); err != nil {
		return err
	}
	err := os.Rename(tmp, path)
	if err == nil {
		return nil
	}
	aside := fmt.Sprintf("%s.old%d", path, time.Now().UnixNano())
	if os.Rename(path, aside) != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func ensureComposer(ctx context.Context, root string) error {
	path := php.ComposerPhar(root)
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}

	// The phar is the one executable install does not get from the signed manifest or a
	// pinned internal/download call, so verify it the same way those do: against the
	// SHA-256 getcomposer.org publishes for it, fetched separately from the phar itself.
	// latest-stable moves, so the checksum cannot be pinned in the source; a missing or
	// malformed one fails the install rather than leaving an unverified phar in tools/.
	sum, err := composerChecksum(ctx, composerURL)
	if err != nil {
		return err
	}
	return download.File(ctx, nil, composerURL, path, sum, nil)
}

// composerChecksum fetches the SHA-256 published for the phar at url: the file at
// url + ".sha256sum", in sha256sum format ("<hex>  composer.phar"). Anything other than
// one well-formed hex digest is an error.
func composerChecksum(ctx context.Context, url string) (string, error) {
	sumURL := url + ".sha256sum"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sumURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: %s", sumURL, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(body))
	if len(fields) == 0 {
		return "", fmt.Errorf("GET %s: empty checksum file", sumURL)
	}
	sum := fields[0]
	if raw, err := hex.DecodeString(sum); err != nil || len(raw) != sha256.Size {
		return "", fmt.Errorf("GET %s: malformed SHA-256 %q", sumURL, sum)
	}
	return sum, nil
}
