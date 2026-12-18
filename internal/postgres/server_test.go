package postgres

import (
	"slices"
	"testing"
)

func TestLocaleArgs(t *testing.T) {
	builtin := []string{"--locale=C", "--locale-provider=builtin", "--builtin-locale=C.UTF-8"}
	for version, want := range map[string][]string{
		"initdb (PostgreSQL) 18.6\n":  builtin,
		"initdb (PostgreSQL) 17.12\n": builtin,
		"initdb (PostgreSQL) 19beta1": builtin,
		"initdb (PostgreSQL) 16.16\n": {"--locale=C"},
		"initdb (PostgreSQL) 14.25\n": {"--locale=C"},
		"":                            {"--locale=C"},
	} {
		if got := localeArgs(version); !slices.Equal(got, want) {
			t.Errorf("localeArgs(%q) = %q, want %q", version, got, want)
		}
	}
}
