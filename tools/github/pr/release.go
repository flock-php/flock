package pr

import (
	"context"
	"fmt"
	"io"

	"github.com/google/go-github/v93/github"

	"flock/tools/github/contribution"
)

func Release(ctx context.Context, client *github.Client, owner, repository string, eventData []byte, out ...io.Writer) error {
	current, err := newState(client, owner, repository, eventData, out...)
	if err != nil {
		return err
	}
	if current.event.number == 0 {
		current.status("Skipping claim release: the event has no pull request number.")
		return nil
	}
	if err := current.collectRelease(ctx); err != nil {
		return err
	}
	current.planRelease()
	return current.apply(ctx)
}

func (s *state) planRelease() {
	pullRequest := s.observed.pullRequest
	record := s.observed.record
	if pullRequest == nil || pullRequest.Merged {
		s.status("PR #%d: skipping claim release because the PR is missing or merged.", s.event.number)
		return
	}
	if record == nil {
		s.status("PR #%d: no recorded claim to release.", s.event.number)
		return
	}
	if pullRequest.State == "open" && pullRequest.BaseRef == "main" && containsReference(s.observed.links, s.owner, record.Issue) {
		if !s.decision.made ||
			(s.decision.approved != nil && s.decision.approved.Repository == record.Issue.Repository && s.decision.approved.Number == record.Issue.Number) {
			if s.decision.made {
				s.status("PR #%d: keeping the claim because issue %s is still linked and approved.", s.event.number, record.Issue)
			} else {
				s.status("PR #%d: retaining the claim for linked issue %s at this step; no approval decision has been made.", s.event.number, record.Issue)
			}
			return
		}
	}
	s.status("PR #%d: releasing claim for issue %s (PR state %q, base %q, still linked: %t); it no longer qualifies.",
		s.event.number, record.Issue, pullRequest.State, pullRequest.BaseRef, containsReference(s.observed.links, s.owner, record.Issue))
	snapshot := s.issue(record.Issue)
	if snapshot == nil || snapshot.issue == nil {
		s.status("PR #%d: issue %s is unavailable; clearing only the PR claim record.", s.event.number, record.Issue)
		s.queueForgetRecord()
		return
	}
	var remaining []contribution.Claim
	for _, claim := range snapshot.claims {
		if claim.PullRequestNumber != s.event.number {
			remaining = append(remaining, claim)
			continue
		}
		s.status("PR #%d: will delete its claim comment %d from issue %s.", s.event.number, claim.CommentID, record.Issue)
		s.changes = append(s.changes, change{
			kind:       changeDeleteComment,
			repository: record.Issue.Repository,
			commentID:  claim.CommentID,
			issue:      record.Issue,
			missingOK:  true,
		})
	}
	snapshot.claims = remaining
	issue := snapshot.issue
	remainingClaim := contribution.HasAssignedClaimAuthor(issue, remaining) || (len(issue.Assignees) == 0 && len(remaining) != 0)
	wasClaimed := issue.HasLabel(contribution.ClaimedLabel)
	if ((wasClaimed && snapshot.assigner == "") || (!snapshot.assigned && snapshot.assigner == "github-actions[bot]")) &&
		!remainingClaim && issue.State == "open" &&
		len(issue.Assignees) == 0 && !issue.HasLabel(contribution.HelpWantedLabel) {
		s.status("PR #%d: restoring %q on open issue %s because it is unassigned and no claim remains.", s.event.number, contribution.HelpWantedLabel, record.Issue)
		s.changes = append(s.changes, change{
			kind: changeAddLabel, repository: record.Issue.Repository, number: record.Issue.Number,
			label: contribution.HelpWantedLabel, issue: record.Issue,
		})
	} else {
		s.status("PR #%d: deferring any %q change until the assignment check on issue %s (state %q, assignees: %d, remaining claim: %t, label present: %t, latest assigner: %q).",
			s.event.number, contribution.HelpWantedLabel, record.Issue, issue.State, len(issue.Assignees), remainingClaim,
			issue.HasLabel(contribution.HelpWantedLabel), snapshot.assigner)
	}
	if wasClaimed && !remainingClaim {
		s.status("PR #%d: removing %q from issue %s because no qualifying claim remains.", s.event.number, contribution.ClaimedLabel, record.Issue)
		s.changes = append(s.changes, change{
			kind:       changeRemoveLabel,
			repository: record.Issue.Repository,
			number:     record.Issue.Number,
			label:      contribution.ClaimedLabel,
			issue:      record.Issue,
			missingOK:  true,
		})
		issue.Labels = withoutLabel(issue.Labels, contribution.ClaimedLabel)
	} else if !wasClaimed {
		s.status("PR #%d: issue %s already has no %q label.", s.event.number, record.Issue, contribution.ClaimedLabel)
	}
	if remainingClaim {
		s.status("PR #%d: preserving issue %s for the remaining claim.", s.event.number, record.Issue)
		s.queueForgetRecord()
		return
	}
	if contribution.OtherAssignee(issue, record.Author) {
		s.status("PR #%d: preserving assignments on issue %s because another assignee is present.", s.event.number, record.Issue)
		s.queueForgetRecord()
		return
	}
	if !snapshot.assigned || snapshot.assigner != "github-actions[bot]" {
		s.status("PR #%d: will not unassign @%s from issue %s; there is no current assignment by the bot.", s.event.number, record.Author, record.Issue)
		s.queueForgetRecord()
		return
	}
	s.status("PR #%d: will remove the bot's assignment of @%s on issue %s.", s.event.number, record.Author, record.Issue)
	s.changes = append(s.changes, change{
		kind:       changeRemoveAssignee,
		repository: record.Issue.Repository,
		number:     record.Issue.Number,
		user:       record.Author,
		issue:      record.Issue,
		missingOK:  true,
	})
	issue.Assignees = withoutUser(issue.Assignees, record.Author)
	if issue.State == "open" && len(issue.Assignees) == 0 {
		s.status("PR #%d: restoring %q on open issue %s after removing the last assignee.", s.event.number, contribution.HelpWantedLabel, record.Issue)
		s.changes = append(s.changes, change{
			kind:       changeAddLabel,
			repository: record.Issue.Repository,
			number:     record.Issue.Number,
			label:      contribution.HelpWantedLabel,
			issue:      record.Issue,
		})
	} else {
		s.status("PR #%d: leaving %q unchanged after the planned unassignment on issue %s (state %q, remaining assignees: %d).",
			s.event.number, contribution.HelpWantedLabel, record.Issue, issue.State, len(issue.Assignees))
	}
	s.queueForgetRecord()
}

func (s *state) queueForgetRecord() {
	record := s.observed.record
	if record != nil && record.CommentID != 0 {
		s.status("PR #%d: will delete its claim record comment %d for issue %s.", s.event.number, record.CommentID, record.Issue)
		s.changes = append(s.changes, change{
			kind:       changeDeleteComment,
			repository: s.repository,
			commentID:  record.CommentID,
			body:       record.Issue.String(),
			missingOK:  true,
		})
	} else if record != nil {
		s.status("PR #%d: no claim record comment ID to delete for issue %s.", s.event.number, record.Issue)
	}
	s.observed.record = nil
}

func withoutLabel(labels []contribution.Label, name string) []contribution.Label {
	var remaining []contribution.Label
	for _, label := range labels {
		if label.Name != name {
			remaining = append(remaining, label)
		}
	}
	return remaining
}

func withoutUser(users []contribution.User, login string) []contribution.User {
	var remaining []contribution.User
	for _, user := range users {
		if user.Login != login {
			remaining = append(remaining, user)
		}
	}
	return remaining
}

func containsReference(issues []contribution.LinkedIssue, owner string, reference contribution.IssueReference) bool {
	for _, issue := range issues {
		if issue.Owner == owner && issue.Repository == reference.Repository && issue.Number == reference.Number {
			return true
		}
	}
	return false
}

func deleteClaimRecord(ctx context.Context, client *github.Client, owner, repository string, pullRequestNumber int, record *contribution.ClaimRecord) error {
	if record == nil || record.CommentID == 0 {
		return nil
	}
	if err := deleteComment(ctx, client, owner, repository, record.CommentID); err != nil &&
		!contribution.IsNotFound(err) {
		return fmt.Errorf("delete claim record for pull request #%d issue %s: %w", pullRequestNumber, record.Issue, err)
	}
	return nil
}
