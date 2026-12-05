package pr_review

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"

	"flock/tools/github/contribution"
)

func (s *state) collect(ctx context.Context) error {
	if !s.event.valid {
		return nil
	}
	if s.event.kind == workflowRunEventKind {
		number, err := s.resolveWorkflowPullRequest(ctx)
		if err != nil {
			return err
		}
		// The artifact names a review. It does not choose which pull request receives the label.
		if number < 1 {
			return nil
		}
		if number != s.event.review.number {
			s.status("Ignoring review %d: signal PR #%d does not match resolved PR #%d.", s.event.review.reviewID, s.event.review.number, number)
			return nil
		}
		s.event.number = number
	}
	pullRequest, _, err := s.client.PullRequests.Get(ctx, s.owner, s.repository, s.event.number)
	if contribution.IsNotFound(err) {
		s.status("Skipping review labels: PR #%d was not found.", s.event.number)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read pull request #%d: %w", s.event.number, err)
	}
	s.observed.pullRequest = contribution.PullRequestFromGitHub(pullRequest)
	if s.observed.pullRequest == nil {
		s.status("Skipping review labels: GitHub returned no pull request for #%d.", s.event.number)
		return nil
	}
	s.observed.labels = make(labelSet, len(s.observed.pullRequest.Labels))
	for _, label := range s.observed.pullRequest.Labels {
		s.observed.labels[label.Name] = struct{}{}
	}
	if s.event.kind == workflowRunEventKind {
		return s.collectRequestedChanges(ctx, pullRequest)
	}
	return nil
}

func (s *state) collectRequestedChanges(ctx context.Context, pullRequest *github.PullRequest) error {
	if pullRequest == nil || pullRequest.GetState() != "open" || pullRequest.GetMerged() ||
		pullRequest.GetBase().GetRef() != "main" || pullRequest.GetHead().GetSHA() == "" {
		s.status("PR #%d: ignoring the review signal; it requires an open, unmerged PR targeting main with a head commit.", s.event.number)
		return nil
	}
	review, _, err := s.client.PullRequests.GetReview(ctx, s.owner, s.repository, s.event.number, s.event.review.reviewID)
	if contribution.IsNotFound(err) {
		s.status("PR #%d: review %d was not found.", s.event.number, s.event.review.reviewID)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read review %d for pull request #%d: %w", s.event.review.reviewID, s.event.number, err)
	}
	// A push during this workflow does not rerun it, so do not drop the review when its commit is no longer the head.
	if review == nil || review.GetID() != s.event.review.reviewID ||
		!strings.EqualFold(review.GetState(), "changes_requested") ||
		review.GetSubmittedAt().IsZero() || review.GetUser().GetLogin() == "" ||
		review.GetCommitID() == "" {
		s.status("PR #%d: ignoring review %d; GitHub did not return a matching, submitted changes-requested review with an author and commit.",
			s.event.number, s.event.review.reviewID)
		return nil
	}
	permission, _, err := s.client.Repositories.GetPermissionLevel(ctx, s.owner, s.repository, review.GetUser().GetLogin())
	if contribution.IsNotFound(err) {
		s.status("PR #%d: ignoring review %d; no repository role was found for @%s.", s.event.number, review.GetID(), review.GetUser().GetLogin())
		return nil
	}
	if err != nil {
		return fmt.Errorf("read repository role for review author @%s: %w", review.GetUser().GetLogin(), err)
	}
	if permission == nil || (permission.GetRoleName() != "admin" && permission.GetRoleName() != "maintain") {
		s.status("PR #%d: ignoring review %d; @%s has role %q, and admin or maintain is required.",
			s.event.number, review.GetID(), review.GetUser().GetLogin(), permission.GetRoleName())
		return nil
	}
	superseded, err := s.hasLaterDecisiveReview(ctx, review)
	if err != nil {
		return err
	}
	if superseded {
		return nil
	}
	stale, err := s.hasLaterReviewRequest(ctx, review.GetSubmittedAt().Time)
	if err != nil {
		return err
	}
	if stale {
		return nil
	}
	s.observed.validMaintainerReview = true
	s.status("PR #%d: accepted changes-requested review %d from @%s (%s).", s.event.number, review.GetID(), review.GetUser().GetLogin(), permission.GetRoleName())
	return nil
}

func (s *state) resolveWorkflowPullRequest(ctx context.Context) (int, error) {
	if s.event.workflow.headOwner != "" && s.event.workflow.headBranch != "" {
		return s.pullRequestForHead(ctx)
	}
	s.status("Workflow run %d: using PR #%d from the workflow payload.", s.event.workflow.runID, s.event.workflow.pullRequest)
	return s.event.workflow.pullRequest, nil
}

func (s *state) pullRequestForHead(ctx context.Context) (int, error) {
	head := s.event.workflow.headOwner + ":" + s.event.workflow.headBranch
	options := &github.PullRequestListOptions{
		State:       "open",
		Head:        head,
		Base:        "main",
		ListOptions: github.ListOptions{PerPage: 100},
	}
	var matches []int
	for {
		pulls, response, err := s.client.PullRequests.List(ctx, s.owner, s.repository, options)
		if err != nil {
			return 0, fmt.Errorf("list pull requests for %s: %w", head, err)
		}
		for _, pull := range pulls {
			if pull.GetNumber() < 1 || pull.GetState() != "open" || pull.GetBase().GetRef() != "main" ||
				pull.GetHead().GetRef() != s.event.workflow.headBranch ||
				pull.GetHead().GetRepo().GetOwner().GetLogin() != s.event.workflow.headOwner {
				continue
			}
			matches = append(matches, pull.GetNumber())
		}
		if response == nil || response.NextPage == 0 {
			break
		}
		if options.Page == response.NextPage {
			return 0, fmt.Errorf("list pull requests for %s: page did not advance", head)
		}
		options.Page = response.NextPage
	}
	if len(matches) != 1 {
		s.status("Ignoring workflow run %d: expected one open PR targeting main from %q, found %d.", s.event.workflow.runID, head, len(matches))
		return 0, nil
	}
	if s.event.workflow.pullRequest > 0 && matches[0] != s.event.workflow.pullRequest {
		s.status("Ignoring workflow run %d: head %q resolved to PR #%d, but the workflow names PR #%d.",
			s.event.workflow.runID, head, matches[0], s.event.workflow.pullRequest)
		return 0, nil
	}
	s.status("Workflow run %d: resolved head %q to PR #%d.", s.event.workflow.runID, head, matches[0])
	return matches[0], nil
}

func (s *state) hasLaterDecisiveReview(ctx context.Context, review *github.PullRequestReview) (bool, error) {
	submittedAt := review.GetSubmittedAt().Time
	options := &github.ListOptions{PerPage: 100}
	for {
		reviews, response, err := s.client.PullRequests.ListReviews(ctx, s.owner, s.repository, s.event.number, options)
		if err != nil {
			return false, fmt.Errorf("list reviews for pull request #%d: %w", s.event.number, err)
		}
		for _, candidate := range reviews {
			if candidate.GetID() == review.GetID() || candidate.GetSubmittedAt().Time.IsZero() ||
				!candidate.GetSubmittedAt().Time.After(submittedAt) {
				continue
			}
			state := candidate.GetState()
			if strings.EqualFold(state, "approved") || strings.EqualFold(state, "dismissed") {
				s.status("PR #%d: ignoring review %d because later review %d is %q.", s.event.number, review.GetID(), candidate.GetID(), state)
				return true, nil
			}
		}
		if response == nil || response.NextPage == 0 {
			return false, nil
		}
		if options.Page == response.NextPage {
			return false, fmt.Errorf("list reviews for pull request #%d: page did not advance", s.event.number)
		}
		options.Page = response.NextPage
	}
}

func (s *state) hasLaterReviewRequest(ctx context.Context, submittedAt time.Time) (bool, error) {
	bypass := contribution.BypassesGate(s.observed.pullRequest)
	author := ""
	if s.observed.pullRequest != nil {
		author = s.observed.pullRequest.Author.Login
	}
	options := &github.ListOptions{PerPage: 100}
	for {
		events, response, err := s.client.Issues.ListIssueEvents(ctx, s.owner, s.repository, s.event.number, options)
		if err != nil {
			return false, fmt.Errorf("list events for pull request #%d: %w", s.event.number, err)
		}
		for _, event := range events {
			if event.GetEvent() != "review_requested" || event.GetCreatedAt().Time.IsZero() ||
				!event.GetCreatedAt().Time.After(submittedAt) {
				continue
			}
			requester := event.GetActor().GetLogin()
			if bypass || (author != "" && strings.EqualFold(requester, author)) {
				s.status("PR #%d: ignoring review %d because @%s requested another review afterward.", s.event.number, s.event.review.reviewID, requester)
				return true, nil
			}
		}
		if response == nil || response.NextPage == 0 {
			return false, nil
		}
		if options.Page == response.NextPage {
			return false, fmt.Errorf("list events for pull request #%d: page did not advance", s.event.number)
		}
		options.Page = response.NextPage
	}
}
