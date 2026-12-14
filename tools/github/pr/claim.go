package pr

import (
	"context"
	"fmt"
	"io"

	"github.com/google/go-github/v93/github"

	"flock/tools/github/contribution"
)

func Claim(ctx context.Context, client *github.Client, owner, repository string, eventData []byte, out ...io.Writer) error {
	current, err := newState(client, owner, repository, eventData, out...)
	if err != nil {
		return err
	}
	if current.event.number == 0 {
		current.status("Skipping issue claim: the event has no pull request number.")
		return nil
	}
	if err := current.collectClaim(ctx); err != nil {
		return err
	}
	current.planClaim()
	return current.apply(ctx)
}

func (s *state) planClaim() {
	pullRequest := s.observed.pullRequest
	if pullRequest == nil || pullRequest.State == "closed" || pullRequest.Merged || pullRequest.BaseRef != "main" {
		s.status("PR #%d: skipping issue claim; it requires an open, unmerged PR targeting main.", s.event.number)
		return
	}
	s.resolve()
	target := s.claimTarget()
	if target == nil {
		s.status("PR #%d has no eligible issue claim.", s.event.number)
		return
	}
	snapshot := s.issue(*target)
	s.status("PR #%d: checking claim for eligible issue %s.", s.event.number, target)
	hasPullRequestClaim := false
	if snapshot != nil {
		for _, claim := range snapshot.claims {
			if claim.PullRequestNumber == s.event.number {
				hasPullRequestClaim = true
				break
			}
		}
	}
	if s.observed.record == nil {
		s.status("PR #%d: recording the claim for issue %s on the PR.", s.event.number, target)
		s.changes = append(s.changes, change{
			kind:       changeComment,
			repository: s.repository,
			number:     s.event.number,
			body: fmt.Sprintf(
				"<!-- pr-gate:claim issue=%s author=%s -->\n\nThis pull request claims issue #%d.",
				*target, pullRequest.Author.Login, target.Number,
			),
			issue: *target,
		})
		s.observed.record = &contribution.ClaimRecord{Issue: *target, Author: pullRequest.Author.Login}
	} else {
		s.status("PR #%d: the claim for issue %s is already recorded on the PR.", s.event.number, target)
	}
	if !hasPullRequestClaim {
		s.status("PR #%d: recording the claim on issue %s.", s.event.number, target)
		s.changes = append(s.changes, change{
			kind:       changeComment,
			repository: target.Repository,
			number:     target.Number,
			body: fmt.Sprintf("<!-- pr-gate:claim pr=%d author=%s -->\n\nIssue claimed by @%s in PR #%d.",
				s.event.number, pullRequest.Author.Login, pullRequest.Author.Login, s.event.number),
			issue: *target,
		})
	} else {
		s.status("PR #%d: the claim is already recorded on issue %s.", s.event.number, target)
	}
	if snapshot == nil || snapshot.issue == nil {
		s.status("PR #%d: skipping claim labels and assignment because issue %s is unavailable.", s.event.number, target)
		return
	}
	issue := snapshot.issue
	if !s.observed.claimedLabelExists {
		s.status("PR #%d: the repository needs the %q label before marking the claim.", s.event.number, contribution.ClaimedLabel)
		s.changes = append(s.changes, change{kind: changeCreateLabel})
		s.observed.claimedLabelExists = true
	}
	if !issue.HasAssignee(pullRequest.Author.Login) {
		s.status("PR #%d: will assign @%s to claimed issue %s.", s.event.number, pullRequest.Author.Login, target)
		s.changes = append(s.changes, change{
			kind:       changeAddAssignee,
			repository: target.Repository,
			number:     target.Number,
			user:       pullRequest.Author.Login,
			issue:      *target,
		})
	} else {
		s.status("PR #%d: @%s is already assigned to claimed issue %s.", s.event.number, pullRequest.Author.Login, target)
	}
	if !issue.HasLabel(contribution.ClaimedLabel) {
		s.status("PR #%d: will add %q to issue %s.", s.event.number, contribution.ClaimedLabel, target)
		s.changes = append(s.changes, change{
			kind:       changeAddLabel,
			repository: target.Repository,
			number:     target.Number,
			label:      contribution.ClaimedLabel,
			issue:      *target,
		})
	} else {
		s.status("PR #%d: issue %s already has %q.", s.event.number, target, contribution.ClaimedLabel)
	}
	if issue.HasLabel(contribution.HelpWantedLabel) {
		s.status("PR #%d: will remove %q from issue %s because it is claimed.", s.event.number, contribution.HelpWantedLabel, target)
		s.changes = append(s.changes, change{
			kind:       changeRemoveLabel,
			repository: target.Repository,
			number:     target.Number,
			label:      contribution.HelpWantedLabel,
			issue:      *target,
			missingOK:  true,
		})
	} else {
		s.status("PR #%d: issue %s already has no %q label.", s.event.number, target, contribution.HelpWantedLabel)
	}
	if !hasLabel(pullRequest, contribution.ClaimedLabel) {
		s.status("PR #%d: will add %q to the PR to mark its issue claim.", s.event.number, contribution.ClaimedLabel)
		s.changes = append(s.changes, change{
			kind:       changeAddLabel,
			repository: s.repository,
			number:     s.event.number,
			label:      contribution.ClaimedLabel,
			issue:      contribution.IssueReference{Repository: s.repository, Number: s.event.number},
		})
	} else {
		s.status("PR #%d: the PR already has %q.", s.event.number, contribution.ClaimedLabel)
	}
}

func (s *state) claimTarget() *contribution.IssueReference {
	if s.observed.record != nil {
		if !containsReference(s.observed.links, s.owner, s.observed.record.Issue) {
			s.status("PR #%d: existing claim for issue %s cannot be reused because the issue is no longer linked.", s.event.number, s.observed.record.Issue)
			return nil
		}
		if s.decision.approved == nil || s.decision.approved.Repository != s.observed.record.Issue.Repository || s.decision.approved.Number != s.observed.record.Issue.Number {
			s.status("PR #%d: existing claim for issue %s cannot be reused because that issue was not approved.", s.event.number, s.observed.record.Issue)
			return nil
		}
		issue := s.observed.record.Issue
		return &issue
	}
	return s.decision.approved
}

func (s *state) ensureClaimedLabel(ctx context.Context) error {
	_, _, err := s.client.Issues.GetLabel(ctx, s.owner, s.repository, contribution.ClaimedLabel)
	if err == nil {
		return fmt.Errorf("%w: repository label %q already exists", errChangeSkipped, contribution.ClaimedLabel)
	}
	if !contribution.IsNotFound(err) {
		return fmt.Errorf("read %q label in repository %s/%s: %w", contribution.ClaimedLabel, s.owner, s.repository, err)
	}
	color, description := "0e8a16", "A pull request has claimed this issue"
	_, _, err = s.client.Issues.CreateLabel(ctx, s.owner, s.repository, github.CreateIssueLabelRequest{
		Name: contribution.ClaimedLabel, Color: &color, Description: &description,
	})
	if err != nil {
		return fmt.Errorf("create %q label in repository %s/%s: %w", contribution.ClaimedLabel, s.owner, s.repository, err)
	}
	return nil
}

func hasLabel(item *contribution.PullRequest, name string) bool {
	if item == nil {
		return false
	}
	for _, label := range item.Labels {
		if label.Name == name {
			return true
		}
	}
	return false
}
