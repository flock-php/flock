package issue

import (
	"context"
	"fmt"
	"io"

	"github.com/google/go-github/v93/github"

	"flock/tools/github/contribution"
)

// state is one issue run.
// observed is the GitHub picture collected before any write.
// decision is what the step concludes from that picture.
// changes is applied to GitHub only after the decision is finished.
type state struct {
	client     *github.Client
	owner      string
	repository string
	event      issueEvent
	log        func(string, ...any)

	observed observed
	decision decision
	changes  []labelChange
}

type observed struct {
	permission string
	issue      *contribution.Issue
	claims     []contribution.Claim
}

type decision struct {
	triage triageDecision
}

type labelChange struct {
	add   bool
	label string
}

func newState(client *github.Client, owner, repository string, data []byte, out ...io.Writer) (*state, error) {
	event, err := parseIssueEvent(data)
	if err != nil {
		return nil, fmt.Errorf("parse issue event: %w", err)
	}
	return &state{client: client, owner: owner, repository: repository, event: event, log: contribution.Status(out...)}, nil
}

func (s *state) status(format string, args ...any) {
	if s.log != nil {
		s.log(format, args...)
	}
}

func (s *state) handles(action string) bool {
	if s.event.action != action || s.event.issue.Number == 0 {
		s.status("Skipping issue %s: event action is %q and issue number is %d; expected %q and an issue number.",
			action, s.event.action, s.event.issue.Number, action)
		return false
	}
	s.status("Checking issue #%d for %s.", s.event.issue.Number, action)
	return true
}

func (s *state) apply(ctx context.Context) error {
	if s.decision.triage != triageNeedsTriage && s.decision.triage != triageBypass {
		return fmt.Errorf("unknown triage decision %d", s.decision.triage)
	}
	for _, change := range s.changes {
		if change.add {
			s.status("Issue #%d: adding %q.", s.event.issue.Number, change.label)
			if _, _, err := s.client.Issues.AddLabelsToIssue(ctx, s.owner, s.repository, s.event.issue.Number, []string{change.label}); err != nil {
				return fmt.Errorf("add %q label to issue #%d: %w", change.label, s.event.issue.Number, err)
			}
			s.status("Issue #%d: added %q.", s.event.issue.Number, change.label)
			continue
		}
		s.status("Issue #%d: removing %q.", s.event.issue.Number, change.label)
		_, err := s.client.Issues.RemoveLabelForIssue(ctx, s.owner, s.repository, s.event.issue.Number, change.label)
		if contribution.IsNotFound(err) {
			s.status("Issue #%d: removal of %q returned not found.", s.event.issue.Number, change.label)
		} else if err != nil {
			return fmt.Errorf("remove %q label from issue #%d: %w", change.label, s.event.issue.Number, err)
		} else {
			s.status("Issue #%d: removed %q.", s.event.issue.Number, change.label)
		}
	}
	return nil
}
