package pr

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/go-github/v93/github"

	"flock/tools/github/contribution"
)

var errChangeSkipped = errors.New("change skipped")

type changeKind string

const (
	changeComment         changeKind = "comment"
	changePullState       changeKind = "pull-state"
	changeDeleteComment   changeKind = "delete-comment"
	changeAddLabel        changeKind = "add-label"
	changeRemoveLabel     changeKind = "remove-label"
	changeAddAssignee     changeKind = "add-assignee"
	changeRemoveAssignee  changeKind = "remove-assignee"
	changeCreateLabel     changeKind = "create-label"
	changeSetMilestone    changeKind = "set-milestone"
	changeRemoveMilestone changeKind = "remove-milestone"
)

type change struct {
	kind       changeKind
	repository string
	number     int
	commentID  int64
	body       string
	label      string
	user       string
	pullState  string
	milestone  int
	issue      contribution.IssueReference
	missingOK  bool
}

func (s *state) apply(ctx context.Context) error {
	for _, change := range s.changes {
		err := s.applyChange(ctx, change)
		if errors.Is(err, errChangeSkipped) {
			s.status("PR #%d: %s.", s.event.number, err)
			continue
		}
		if err != nil {
			return err
		}
		s.status("PR #%d: %s.", s.event.number, change.description())
	}
	return nil
}

func (s *state) applyChange(ctx context.Context, change change) error {
	switch change.kind {
	case changeComment:
		return createComment(ctx, s.client, s.owner, change.repository, change.number, change.body)
	case changePullState:
		return setPullRequestState(ctx, s.client, s.owner, s.repository, change.number, change.pullState)
	case changeDeleteComment:
		if change.commentID == 0 {
			return fmt.Errorf("%w: no comment ID to delete", errChangeSkipped)
		}
		err := deleteComment(ctx, s.client, s.owner, change.repository, change.commentID)
		if change.missingOK && contribution.IsNotFound(err) {
			return fmt.Errorf("%w: comment %d in %s was not found", errChangeSkipped, change.commentID, change.repository)
		}
		if err != nil {
			if change.issue.Number != 0 {
				return fmt.Errorf("delete issue claim for %s: %w", change.issue, err)
			}
			return fmt.Errorf("delete claim record for pull request #%d issue %s: %w", s.event.number, change.body, err)
		}
		return nil
	case changeAddLabel:
		if _, _, err := s.client.Issues.AddLabelsToIssue(ctx, s.owner, change.repository, change.number, []string{change.label}); err != nil {
			if change.label == contribution.HelpWantedLabel {
				return fmt.Errorf("restore %q label on issue %s: %w", change.label, change.issue, err)
			}
			if change.number == s.event.number && change.repository == s.repository {
				return fmt.Errorf("add %q label to pull request #%d: %w", change.label, change.number, err)
			}
			return fmt.Errorf("add %q label to %s: %w", change.label, change.issue, err)
		}
		return nil
	case changeRemoveLabel:
		_, err := s.client.Issues.RemoveLabelForIssue(ctx, s.owner, change.repository, change.number, change.label)
		if change.missingOK && contribution.IsNotFound(err) {
			return fmt.Errorf("%w: removing %q from issue %s returned not found", errChangeSkipped, change.label, change.issue)
		}
		if err != nil {
			return fmt.Errorf("remove %q label from issue %s: %w", change.label, change.issue, err)
		}
		return nil
	case changeAddAssignee:
		item, _, err := s.client.Issues.AddAssignees(ctx, s.owner, change.repository, change.number, []string{change.user})
		if err != nil {
			return fmt.Errorf("assign issue %s to @%s: %w", change.issue, change.user, err)
		}
		if !contribution.IssueFromGitHub(item).HasAssignee(change.user) {
			s.status("PR #%d: GitHub did not confirm @%s as an assignee on issue %s; continuing with the claim.", s.event.number, change.user, change.issue)
		}
		return nil
	case changeRemoveAssignee:
		_, _, err := s.client.Issues.RemoveAssignees(ctx, s.owner, change.repository, change.number, []string{change.user})
		if change.missingOK && contribution.IsNotFound(err) {
			return fmt.Errorf("%w: unassigning @%s from issue %s returned not found", errChangeSkipped, change.user, change.issue)
		}
		if err != nil {
			return fmt.Errorf("remove @%s from issue %s: %w", change.user, change.issue, err)
		}
		return nil
	case changeCreateLabel:
		return s.ensureClaimedLabel(ctx)
	case changeSetMilestone:
		if _, _, err := s.client.Issues.Update(ctx, s.owner, s.repository, change.number, github.UpdateIssueRequest{Milestone: &change.milestone}); err != nil {
			return fmt.Errorf("set milestone on pull request #%d: %w", change.number, err)
		}
		return nil
	case changeRemoveMilestone:
		return s.removeMilestone(ctx, change)
	default:
		return fmt.Errorf("unknown github change %q", change.kind)
	}
}

func (s *state) removeMilestone(ctx context.Context, change change) error {
	var removeErr error
	for attempt := 0; attempt < maxMilestoneRemovals; attempt++ {
		_, _, removeErr = s.client.Issues.RemoveMilestone(ctx, s.owner, change.repository, change.number)
		if removeErr == nil {
			return nil
		}
		if contribution.IsNotFound(removeErr) {
			return fmt.Errorf("%w: removing milestone from issue %s returned not found", errChangeSkipped, change.issue)
		}
		if attempt == maxMilestoneRemovals-1 {
			break
		}
		s.status("PR #%d: milestone removal from issue %s failed on attempt %d of %d; retrying in %s.",
			s.event.number, change.issue, attempt+1, maxMilestoneRemovals, gateRetryDelay)
		if err := wait(ctx, gateRetryDelay); err != nil {
			return err
		}
	}
	return fmt.Errorf("remove milestone from issue %s: %w", change.issue, removeErr)
}

func (change change) description() string {
	switch change.kind {
	case changeComment:
		return fmt.Sprintf("added a comment to %s#%d", change.repository, change.number)
	case changePullState:
		return fmt.Sprintf("set pull request state to %s", change.pullState)
	case changeDeleteComment:
		return fmt.Sprintf("deleted comment %d from %s", change.commentID, change.repository)
	case changeAddLabel:
		return fmt.Sprintf("added %q to %s#%d", change.label, change.repository, change.number)
	case changeRemoveLabel:
		return fmt.Sprintf("removed %q from %s#%d", change.label, change.repository, change.number)
	case changeAddAssignee:
		return fmt.Sprintf("submitted assignment request for @%s on %s#%d", change.user, change.repository, change.number)
	case changeRemoveAssignee:
		return fmt.Sprintf("unassigned @%s from %s#%d", change.user, change.repository, change.number)
	case changeCreateLabel:
		return fmt.Sprintf("created the %q label", contribution.ClaimedLabel)
	case changeSetMilestone:
		return fmt.Sprintf("set pull request milestone to #%d", change.milestone)
	case changeRemoveMilestone:
		return fmt.Sprintf("removed milestone from %s", change.issue)
	default:
		return fmt.Sprintf("applied %q", change.kind)
	}
}
