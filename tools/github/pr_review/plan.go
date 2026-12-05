package pr_review

import (
	"strings"

	"flock/tools/github/contribution"
)

func (s *state) plan() {
	if s.event.kind == workflowRunEventKind {
		s.planRequestedChanges()
		return
	}
	pullRequest := s.observed.pullRequest
	if pullRequest == nil {
		return
	}
	if pullRequest.State != "open" || pullRequest.Merged || pullRequest.BaseRef != "main" {
		s.status("PR #%d: skipping review labels; state is %q, merged is %t, and base is %q. Expected an open, unmerged PR targeting main.",
			s.event.number, pullRequest.State, pullRequest.Merged, pullRequest.BaseRef)
		return
	}
	switch s.event.action {
	case "opened":
		if contribution.BypassesGate(pullRequest) {
			s.status("PR #%d: skipping the initial review label; author @%s bypasses the contributor gate (type %q, association %q).",
				s.event.number, pullRequest.Author.Login, pullRequest.Author.Type, pullRequest.AuthorAssociation)
			return
		}
		s.status("PR #%d: selecting review requested status for a new contributor PR.", s.event.number)
	case "review_requested":
		if contribution.BypassesGate(pullRequest) {
			s.status("PR #%d: accepting the review request from @%s because the PR bypasses the contributor gate.", s.event.number, s.event.sender)
		} else if strings.EqualFold(s.event.sender, pullRequest.Author.Login) {
			s.status("PR #%d: accepting the review request because @%s is the PR author.", s.event.number, s.event.sender)
		} else {
			s.status("PR #%d: ignoring review request from @%s; only the PR author @%s can reset review labels for this PR.",
				s.event.number, s.event.sender, pullRequest.Author.Login)
			return
		}
	default:
		s.status("PR #%d: no review label policy for action %q.", s.event.number, s.event.action)
		return
	}
	s.planLabels(reviewRequestedLabel, changesRequestedLabel)
}

func (s *state) planRequestedChanges() {
	if !s.observed.validMaintainerReview {
		return
	}
	s.planLabels(changesRequestedLabel, reviewRequestedLabel)
}

func (s *state) planLabels(want, unwanted string) {
	if !s.observed.labels.Has(want) {
		s.status("PR #%d: will add %q.", s.event.number, want)
		s.changes = append(s.changes, change{kind: addLabel, label: want})
	} else {
		s.status("PR #%d: %q is already present.", s.event.number, want)
	}
	if s.observed.labels.Has(unwanted) {
		s.status("PR #%d: will remove %q.", s.event.number, unwanted)
		s.changes = append(s.changes, change{kind: removeLabel, label: unwanted})
	} else {
		s.status("PR #%d: %q is already absent.", s.event.number, unwanted)
	}
}
