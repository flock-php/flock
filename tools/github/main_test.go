package main

import "testing"

func TestParseRepository(t *testing.T) {
	owner, repository, err := parseRepository("flock-php/flock")
	if err != nil || owner != "flock-php" || repository != "flock" {
		t.Fatalf("parseRepository() = %q, %q, %v", owner, repository, err)
	}
	if _, _, err := parseRepository("flock-php"); err == nil {
		t.Fatal("malformed repository returned nil error")
	}
}

func TestParseCommand(t *testing.T) {
	tests := []struct {
		args []string
		want command
	}{
		{[]string{"pr"}, command{name: "pr"}},
		{[]string{"merge"}, command{name: "merge"}},
		{[]string{"issue", "triage"}, command{name: "issue triage"}},
		{[]string{"issue", "assignment"}, command{name: "issue assignment"}},
		{[]string{"release-sync", "134", "2"}, command{name: "release-sync", pullRequest: 134, milestone: 2}},
	}
	for _, test := range tests {
		got, err := parseCommand(test.args)
		if err != nil || got != test.want {
			t.Errorf("parseCommand(%q) = %+v, %v; want %+v", test.args, got, err, test.want)
		}
	}
}

func TestRunRejectsInvalidCommandsBeforeReadingEnvironment(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "")
	const usage = "usage: github pr | issue triage|assignment | merge | release-sync <pr-number> <milestone-number>"
	for _, args := range [][]string{
		nil,
		{"pr-review"},
		{"pr", "extra"},
		{"issue"},
		{"issue triage"},
		{"issue", "close"},
		{"release-sync", "134"},
		{"release-sync", "0", "2"},
		{"release-sync", "134", "abc"},
		{"release-sync", "134", "-1"},
	} {
		if err := run(t.Context(), args); err == nil || err.Error() != usage {
			t.Errorf("run(%q) = %v; want %q", args, err, usage)
		}
	}
}

func TestNewGitHubClientUsesTheConfiguredAPIURL(t *testing.T) {
	client, err := newGitHubClient("https://github.example/api/v3", "token")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := client.BaseURL(), "https://github.example/api/v3/"; got != want {
		t.Fatalf("client base URL = %q, want %q", got, want)
	}
	if _, err := newGitHubClient("://invalid", "token"); err == nil {
		t.Fatal("newGitHubClient() accepted an invalid URL")
	}
}
