package apps

import (
	"context"
	"errors"
	"fmt"
	"os"

	"flock/internal/sitetype"
)

// empty is an empty folder, for a project that is started by hand.
type empty struct{}

func (empty) Key() string  { return "empty" }
func (empty) Name() string { return "Empty" }

// SiteType is PHP, what an empty folder is served as until it holds another type's project.
func (empty) SiteType() string { return sitetype.PHP }

func (empty) Create(_ context.Context, job Job) error {
	if err := os.Mkdir(job.Dir, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: destination %s already exists", ErrInvalid, job.Dir)
		}
		return fmt.Errorf("create project directory: %w", err)
	}
	return nil
}
