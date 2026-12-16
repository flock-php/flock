package issue

import (
	"context"
	"fmt"
	"io"

	"github.com/google/go-github/v93/github"

	"flock/tools/github/contribution"
)

const noPlansLabel = "no plans"

func Close(ctx context.Context, client *github.Client, owner, repository string, data []byte, out ...io.Writer) error {
	current, err := newState(client, owner, repository, data, out...)
	if err != nil {
		return err
	}
	if !current.handles("closed") {
		return nil
	}
	return current.reconcileNoPlans(ctx)
}

func Reopen(ctx context.Context, client *github.Client, owner, repository string, data []byte, out ...io.Writer) error {
	current, err := newState(client, owner, repository, data, out...)
	if err != nil {
		return err
	}
	if !current.handles("reopened") {
		return nil
	}
	return current.reconcileNoPlans(ctx)
}

func (s *state) reconcileNoPlans(ctx context.Context) error {
	item, _, err := s.client.Issues.Get(ctx, s.owner, s.repository, s.event.issue.Number)
	if contribution.IsNotFound(err) {
		s.status("Skipping label reconciliation: issue #%d was not found.", s.event.issue.Number)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read issue #%d: %w", s.event.issue.Number, err)
	}
	if item == nil {
		return fmt.Errorf("read issue #%d: GitHub returned no issue", s.event.issue.Number)
	}
	want := item.GetState() == "closed" && item.GetStateReason() == "not_planned"
	has := contribution.IssueFromGitHub(item).HasLabel(noPlansLabel)
	if want != has {
		s.changes = append(s.changes, labelChange{add: want, label: noPlansLabel})
	}
	return s.apply(ctx)
}
