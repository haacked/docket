package config

import (
	"strings"
	"testing"
)

func loadBody(t *testing.T, body string) (Config, string, error) {
	t.Helper()
	isolate(t, "")
	path := writeBody(t, body)
	cfg, err := Load(path)
	return cfg, path, err
}

func TestLoadReadsTheEffortTable(t *testing.T) {
	cfg, _, err := loadBody(t, "[effort]\nreview = \"xhigh\"\nown_pr = \"high\"\nask = \"medium\"\n")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if want := (Effort{Review: "xhigh", OwnPR: "high", Ask: "medium"}); cfg.Effort != want {
		t.Errorf("effort = %+v, want %+v", cfg.Effort, want)
	}
}

func TestLoadAcceptsEveryLevelAndAnEmptyOne(t *testing.T) {
	for _, level := range append([]string{""}, EffortLevels...) {
		if _, _, err := loadBody(t, "[effort]\nreview = \""+level+"\"\n"); err != nil {
			t.Errorf("Load refused effort.review = %q: %v", level, err)
		}
	}
}

func TestLoadWithNoEffortTablePassesNoLevel(t *testing.T) {
	cfg, _, err := loadBody(t, "default_run = \"terminal\"\n")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Effort != (Effort{}) {
		t.Errorf("effort = %+v, want every level empty", cfg.Effort)
	}
}

func TestLoadRefusesAnEffortLevelClaudeDoesNotAccept(t *testing.T) {
	for _, key := range []string{"review", "own_pr", "ask"} {
		_, path, err := loadBody(t, "[effort]\n"+key+" = \"High\"\n")

		if err == nil {
			t.Fatalf("Load accepted effort.%s = \"High\"", key)
		}
		if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "effort."+key) || !strings.Contains(err.Error(), "High") {
			t.Errorf("error = %q, want it to name the file, effort.%s, and the value", err, key)
		}
	}
}

// An empty key means Load accepts the file.
func TestLoadRefusesAKeyInTheEffortTableThatNamesNoLevel(t *testing.T) {
	for _, tc := range []struct{ name, body, key string }{
		{"a top-level key below the header", "[effort]\nreview = \"high\"\nteams = [\"PostHog/team-feature-flags\"]\n", "effort.teams"},
		{"a misspelled key", "[effort]\nown-pr = \"high\"\n", "effort.own-pr"},
		{"a dotted key", "[effort]\nown.pr = \"high\"\n", "effort.own.pr"},
		{"a dotted key beside a level", "[effort]\nreview = \"high\"\nown.pr = \"low\"\n", "effort.own.pr"},
		{"a dotted key at the top level", "effort.own.pr = \"high\"\n", "effort.own.pr"},
		{"a deeper dotted key", "[effort]\na.b.c = \"high\"\n", "effort.a.b.c"},
		{"a dotted key under a table in another case", "[Effort]\nown.pr = \"high\"\n", "Effort.own.pr"},
		{"a sub-table", "[effort.own]\npr = \"high\"\n", "effort.own.pr"},
		{"an inline table", "[effort]\nown = { pr = \"high\" }\n", "effort.own.pr"},
		{"a key below a level", "[effort]\nreview.level = \"high\"\n", "effort.review"},
		{"every level set", "[effort]\nreview = \"high\"\nown_pr = \"low\"\nask = \"medium\"\n", ""},
		{"an unknown top-level key", "colour = \"blue\"\n", ""},
		{"an unknown dotted top-level key", "other.own.pr = \"high\"\n", ""},
		{"an unknown table", "[efforts]\nown.pr = \"high\"\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, path, err := loadBody(t, tc.body)

			if tc.key == "" {
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Load accepted %s", tc.key)
			}
			if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), tc.key) {
				t.Errorf("error = %q, want it to name the file and %s", err, tc.key)
			}
		})
	}
}

func TestLoadAcceptsAnEffortKeyInAnyCase(t *testing.T) {
	cfg, _, err := loadBody(t, "[effort]\nOwn_PR = \"high\"\n")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Effort.OwnPR != "high" {
		t.Errorf("own_pr = %q, want high", cfg.Effort.OwnPR)
	}
}

func TestParseRefusesAnEffortKeySetTwiceInDifferentCase(t *testing.T) {
	isolate(t, "")

	_, err := Parse("config.toml", []byte("[effort]\nreview = \"low\"\nReview = \"max\"\n"))

	if err == nil || !strings.Contains(err.Error(), "Review and review") {
		t.Errorf("Parse = %v, want a refusal that names both spellings", err)
	}
}

func TestForReviewPicksTheLevelByKind(t *testing.T) {
	full := Effort{Review: "xhigh", OwnPR: "high", Ask: "medium"}
	for _, tc := range []struct {
		name     string
		effort   Effort
		ownPR    bool
		override string
		want     string
	}{
		{"someone else's", full, false, "", "xhigh"},
		{"your own", full, true, "", "high"},
		{"your own with no own_pr falls back to review", Effort{Review: "xhigh"}, true, "", "xhigh"},
		{"someone else's with only own_pr", Effort{OwnPR: "high"}, false, "", ""},
		{"nothing set", Effort{}, true, "", ""},
		{"ask never applies to a review", Effort{Ask: "low"}, false, "", ""},
		{"the override wins", full, false, "low", "low"},
		{"the override wins on your own", full, true, "max", "max"},
		{"the override with nothing set", Effort{}, false, "medium", "medium"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.effort.ForReview(tc.ownPR, tc.override); got != tc.want {
				t.Errorf("ForReview(%v, %q) = %q, want %q", tc.ownPR, tc.override, got, tc.want)
			}
		})
	}
}

func TestReloadedTakesTheEffortTable(t *testing.T) {
	running := Config{Effort: Effort{Review: "low"}}

	got := running.Reloaded(Config{Effort: Effort{Review: "max", Ask: "medium"}})

	if want := (Effort{Review: "max", Ask: "medium"}); got.Effort != want {
		t.Errorf("effort = %+v, want %+v", got.Effort, want)
	}
}
