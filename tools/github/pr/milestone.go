package pr

import (
	"context"
	"io"

	"github.com/google/go-github/v93/github"
)

const maxMilestoneRemovals = 3

func Milestone(ctx context.Context, client *github.Client, owner, repository string, eventData []byte, out ...io.Writer) error {
	current, err := newState(client, owner, repository, eventData, out...)
	if err != nil {
		return err
	}
	if current.event.number == 0 {
		current.status("Skipping milestone transfer: the event has no pull request number.")
		return nil
	}
	if err := current.collectMilestone(ctx); err != nil {
		return err
	}
	current.planMilestone()
	return current.apply(ctx)
}

func (s *state) planMilestone() {
	pullRequest := s.observed.pullRequest
	record := s.observed.record
	if pullRequest == nil || pullRequest.State != "open" || pullRequest.BaseRef != "main" {
		s.status("PR #%d: skipping milestone transfer; it requires an open PR targeting main.", s.event.number)
		return
	}
	if record == nil || record.Issue.Repository != s.repository {
		s.status("PR #%d: skipping milestone transfer; no claim record for this repository.", s.event.number)
		return
	}
	snapshot := s.issue(record.Issue)
	if snapshot == nil || snapshot.milestone == 0 {
		s.status("PR #%d: skipping milestone transfer; claimed issue %s has no available milestone.", s.event.number, record.Issue)
		return
	}
	if s.observed.pullRequestMilestone != snapshot.milestone {
		s.status("PR #%d: transferring milestone #%d from claimed issue %s.", s.event.number, snapshot.milestone, record.Issue)
		s.changes = append(s.changes, change{
			kind:      changeSetMilestone,
			number:    s.event.number,
			milestone: snapshot.milestone,
		})
	} else {
		s.status("PR #%d: milestone #%d is already set; only clearing it from claimed issue %s.", s.event.number, snapshot.milestone, record.Issue)
	}
	s.changes = append(s.changes, change{
		kind:       changeRemoveMilestone,
		repository: record.Issue.Repository,
		number:     record.Issue.Number,
		issue:      record.Issue,
	})
}

func pullRequestMilestone(item *github.Issue) int {
	if item == nil || item.Milestone == nil {
		return 0
	}
	return item.Milestone.GetNumber()
}
