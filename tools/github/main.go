// Command github applies Flock's pull request, merge queue and issue-triage policy in GitHub Actions.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/google/go-github/v93/github"

	"flock/tools/github/issue"
	"flock/tools/github/merge"
	"flock/tools/github/pr"
	"flock/tools/github/releasesync"
)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "github:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	cmd, err := parseCommand(args)
	if err != nil {
		return err
	}

	owner, repo, err := parseRepository(os.Getenv("GITHUB_REPOSITORY"))
	if err != nil {
		return err
	}
	token := os.Getenv("GITHUB_TOKEN")
	if token == "" {
		return errors.New("GITHUB_TOKEN is not set")
	}
	client, err := newGitHubClient(apiURL(), token)
	if err != nil {
		return err
	}

	if cmd.name == "release-sync" {
		return releasesync.Run(ctx, client, owner, repo, cmd.pullRequest, cmd.milestone, os.Stdout)
	}

	event, err := os.ReadFile(os.Getenv("GITHUB_EVENT_PATH"))
	if err != nil {
		return err
	}
	switch cmd.name {
	case "pr":
		return pr.Run(ctx, client, owner, repo, event, os.Stdout)
	case "issue triage":
		return issue.Triage(ctx, client, owner, repo, event, os.Stdout)
	case "issue assignment":
		return issue.Assignment(ctx, client, owner, repo, event, os.Stdout)
	case "merge":
		return merge.Run(ctx, client, owner, repo, event, os.Getenv("GITHUB_RUN_ID"), os.Stdout)
	default:
		return fmt.Errorf("unknown command %q", cmd.name)
	}
}

type command struct {
	name        string
	pullRequest int
	milestone   int
}

func parseCommand(args []string) (command, error) {
	switch {
	case len(args) == 1 && (args[0] == "pr" || args[0] == "merge"):
		return command{name: args[0]}, nil
	case len(args) == 2 && args[0] == "issue" && (args[1] == "triage" || args[1] == "assignment"):
		return command{name: "issue " + args[1]}, nil
	case len(args) == 3 && args[0] == "release-sync":
		number, numberErr := strconv.Atoi(args[1])
		milestone, milestoneErr := strconv.Atoi(args[2])
		if numberErr == nil && milestoneErr == nil && number > 0 && milestone > 0 {
			return command{name: "release-sync", pullRequest: number, milestone: milestone}, nil
		}
	}
	return command{}, errors.New("usage: github pr | issue triage|assignment | merge | release-sync <pr-number> <milestone-number>")
}

func newGitHubClient(baseURL, token string) (*github.Client, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(parsed.Path, "/") {
		parsed.Path += "/"
	}
	return github.NewClient(
		github.WithAuthToken(token),
		github.WithURLs(new(parsed.String()), nil),
	)
}

func parseRepository(value string) (string, string, error) {
	owner, name, ok := strings.Cut(value, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("GITHUB_REPOSITORY must be owner/repository, got %q", value)
	}
	return owner, name, nil
}

func apiURL() string {
	if value := os.Getenv("GITHUB_API_URL"); value != "" {
		return value
	}
	return "https://api.github.com"
}
