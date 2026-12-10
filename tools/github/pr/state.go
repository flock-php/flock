package pr

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/google/go-github/v93/github"

	"flock/tools/github/contribution"
)

// state is one pull-request run.
// observed is the GitHub picture collected before any write.
// decision is what the steps conclude from that picture.
// changes is applied to GitHub only after every step has finished.
type state struct {
	client     *github.Client
	owner      string
	repository string
	event      pullRequestEvent
	out        io.Writer

	observed observed
	decision decision
	changes  []change
	loaded   loaded
}

type observed struct {
	pullRequest          *contribution.PullRequest
	files                []contribution.File
	links                []contribution.LinkedIssue
	record               *contribution.ClaimRecord
	issues               map[string]*issueSnapshot
	pullRequestMilestone int
	claimedLabelExists   bool
	gateClosed           bool
}

type issueSnapshot struct {
	issue      *contribution.Issue
	milestone  int
	claims     []contribution.Claim
	assigner   string
	assigned   bool
	assignment bool
}

type decision struct {
	approved *contribution.IssueReference
	denied   *closeReason
	reopen   bool
	made     bool
}

type loaded struct {
	pullRequest          bool
	files                bool
	links                bool
	record               bool
	gateClosed           bool
	claimedLabel         bool
	pullRequestMilestone bool
}

func Run(ctx context.Context, client *github.Client, owner, repository string, eventData []byte, out io.Writer) error {
	current, err := newState(client, owner, repository, eventData, out)
	if err != nil {
		return err
	}
	return current.run(ctx)
}

func newState(client *github.Client, owner, repository string, eventData []byte, out ...io.Writer) (*state, error) {
	event, err := parsePullRequestEvent(eventData)
	if err != nil {
		return nil, fmt.Errorf("parse pull request event: %w", err)
	}
	current := &state{
		client:     client,
		owner:      owner,
		repository: repository,
		event:      event,
		observed:   observed{issues: map[string]*issueSnapshot{}},
	}
	if len(out) != 0 {
		current.out = out[0]
	}
	return current, nil
}

func (s *state) run(ctx context.Context) error {
	if s.event.number == 0 {
		s.status("Skipping PR policy: event %q has no pull request number.", s.event.action)
		return nil
	}
	s.status("Checking PR #%d for %s.", s.event.number, s.event.action)
	if err := s.collect(ctx); err != nil {
		return err
	}
	if s.observed.pullRequest == nil {
		s.status("PR #%d no longer exists.", s.event.number)
		return nil
	}
	s.status("PR #%d is %s, targets %s, and was opened by @%s.", s.event.number, s.observed.pullRequest.State,
		s.observed.pullRequest.BaseRef, s.observed.pullRequest.Author.Login)
	s.plan()
	if len(s.changes) == 0 {
		s.status("PR #%d needs no changes.", s.event.number)
	}
	return s.apply(ctx)
}

func (s *state) plan() {
	if s.observed.pullRequest == nil {
		return
	}
	if s.observed.pullRequest.Merged {
		s.status("PR #%d: skipping policy changes because it is merged.", s.event.number)
		return
	}
	if contribution.BypassesGate(s.observed.pullRequest) {
		s.status("PR #%d: bypassing the contributor gate for author type %q and association %q.",
			s.event.number, s.observed.pullRequest.Author.Type, s.observed.pullRequest.AuthorAssociation)
		s.resolve()
	}
	s.planRelease()
	if !contribution.BypassesGate(s.observed.pullRequest) {
		s.planGate()
		s.planRelease()
	}
	s.planClaim()
	s.planMilestone()
}

func (s *state) issue(reference contribution.IssueReference) *issueSnapshot {
	if s.observed.issues == nil {
		return nil
	}
	return s.observed.issues[reference.String()]
}

func (s *state) resolve() {
	if s.decision.made {
		return
	}
	s.decision.approved, s.decision.denied = s.approval()
	s.decision.made = true
	if s.decision.approved != nil {
		s.status("PR #%d is approved through issue %s.", s.event.number, s.decision.approved)
		return
	}
	if s.decision.denied != nil {
		s.status("PR #%d cannot use issue %s because it is assigned to %s.", s.event.number, s.decision.denied.Issue,
			s.decision.denied.Names)
		return
	}
	s.status("PR #%d has no approved linked issue.", s.event.number)
}

func (s *state) approval() (*contribution.IssueReference, *closeReason) {
	var denied *closeReason
	for _, reference := range s.observed.links {
		if reference.Owner != s.owner || reference.Repository != s.repository {
			s.status("PR #%d: ignoring linked issue %s/%s#%d because it is outside this repository.",
				s.event.number, reference.Owner, reference.Repository, reference.Number)
			continue
		}
		key := contribution.IssueReference{Repository: s.repository, Number: reference.Number}
		snapshot := s.issue(key)
		if snapshot == nil || snapshot.issue == nil {
			s.status("PR #%d: linked issue %s is unavailable.", s.event.number, key)
			continue
		}
		var foreignAuthors []string
		hasOwnClaim := false
		for _, claim := range snapshot.claims {
			if claim.PullRequestNumber != s.event.number {
				foreignAuthors = appendUnique(foreignAuthors, "@"+claim.Author)
			} else if s.observed.pullRequest != nil && strings.EqualFold(claim.Author, s.observed.pullRequest.Author.Login) {
				hasOwnClaim = true
			}
		}
		author := ""
		if s.observed.pullRequest != nil {
			author = s.observed.pullRequest.Author.Login
		}
		approved := contribution.IssueApprovalFor(snapshot.issue, author)
		if snapshot.issue.State == "open" && !snapshot.issue.IsPullRequest && len(snapshot.issue.Assignees) == 0 &&
			snapshot.issue.HasLabel(contribution.ClaimedLabel) && hasOwnClaim {
			approved = true
		}
		if approved && (len(snapshot.issue.Assignees) != 0 || len(foreignAuthors) == 0) {
			s.status("PR #%d: linked issue %s qualifies (author assigned: %t, help wanted: %t, own claim: %t).",
				s.event.number, key, snapshot.issue.HasAssignee(author), snapshot.issue.HasLabel(contribution.HelpWantedLabel), hasOwnClaim)
			result := key
			return &result, nil
		}
		switch {
		case snapshot.issue.IsPullRequest || snapshot.issue.State != "open":
			s.status("PR #%d: linked item %s is not an open issue.", s.event.number, key)
		case len(snapshot.issue.Assignees) != 0:
			s.status("PR #%d: linked issue %s is assigned to someone other than the PR author.", s.event.number, key)
		case len(foreignAuthors) != 0:
			s.status("PR #%d: linked issue %s is already claimed by %s.", s.event.number, key, joinNames(foreignAuthors))
		default:
			s.status("PR #%d: linked issue %s lacks an eligible claim or the %q label.", s.event.number, key, contribution.HelpWantedLabel)
		}
		var names []string
		for _, assignee := range snapshot.issue.Assignees {
			if assignee.Login != author {
				names = appendUnique(names, "@"+assignee.Login)
			}
		}
		if len(names) != 0 && denied == nil {
			denied = &closeReason{Issue: fmt.Sprintf("%s#%d", s.repository, reference.Number), Names: joinNames(names)}
		}
	}
	return nil, denied
}

func joinNames(names []string) string {
	return strings.Join(names, " and ")
}

func (s *state) status(format string, arguments ...any) {
	if s.out == nil {
		return
	}
	_, _ = fmt.Fprintf(s.out, format+"\n", arguments...)
}
