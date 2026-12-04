package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestNewPathsPrefersTheArgumentThenTheEnvironment(t *testing.T) {
	t.Setenv("DOCKET_HOME", "/tmp/from-env")

	paths, err := NewPaths("/tmp/from-arg")
	if err != nil {
		t.Fatal(err)
	}
	if paths.Home != "/tmp/from-arg" {
		t.Errorf("home = %q, want the argument", paths.Home)
	}

	paths, err = NewPaths("")
	if err != nil {
		t.Fatal(err)
	}
	if paths.Home != "/tmp/from-env" {
		t.Errorf("home = %q, want the environment", paths.Home)
	}
}

func TestNewPathsFallsBackToTheHomeDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("DOCKET_HOME", "")
	t.Setenv("HOME", home)

	paths, err := NewPaths("")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".docket"); paths.Home != want {
		t.Errorf("home = %q, want %q", paths.Home, want)
	}
}

func TestPathsLayout(t *testing.T) {
	paths, err := NewPaths("/tmp/docket")
	if err != nil {
		t.Fatal(err)
	}

	for name, got := range map[string]string{
		"index":   paths.Index,
		"lock":    paths.Lock,
		"clones":  paths.Clones,
		"scratch": paths.Scratch,
		"config":  paths.Config,
		"limits":  paths.Limits,
	} {
		if !strings.HasPrefix(got, "/tmp/docket/") {
			t.Errorf("%s = %q, want it under the home directory", name, got)
		}
	}
	if want := "/tmp/docket/limits.jsonl"; paths.Limits != want {
		t.Errorf("limits = %q, want %q", paths.Limits, want)
	}
	if want := "/tmp/docket/clones/haacked/docket/pr-7"; paths.CloneDir("haacked", "docket", 7) != want {
		t.Errorf("clone dir = %q, want %q", paths.CloneDir("haacked", "docket", 7), want)
	}
}

func TestLoadAMissingFileGivesDefaults(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "config.toml"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.DefaultEngine != EngineClaude {
		t.Errorf("default engine = %q, want claude", cfg.DefaultEngine)
	}
	if cfg.DefaultRun != RunBackground {
		t.Errorf("default run = %q, want background", cfg.DefaultRun)
	}
	if strings.HasPrefix(cfg.ReviewCodeDir, "~") {
		t.Errorf("review_code_dir = %q, want the tilde expanded", cfg.ReviewCodeDir)
	}
	if !strings.HasSuffix(cfg.ReviewCodeDir, filepath.Join(".agents", "skills", "review-code")) {
		t.Errorf("review_code_dir = %q, want review-code's installed path", cfg.ReviewCodeDir)
	}
}

func TestLoadReadsTheFileAndFillsTheGaps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	body := "review_code_dir = \"/opt/review-code\"\ngithub_user = \"haacked\"\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.ReviewCodeDir != "/opt/review-code" {
		t.Errorf("review_code_dir = %q", cfg.ReviewCodeDir)
	}
	if cfg.GitHubUser != "haacked" {
		t.Errorf("github_user = %q", cfg.GitHubUser)
	}
	if cfg.DefaultEngine != EngineClaude {
		t.Errorf("default engine = %q, want the default to fill in", cfg.DefaultEngine)
	}
	if cfg.DefaultRun != RunBackground {
		t.Errorf("default run = %q, want the default to fill in", cfg.DefaultRun)
	}
}

func TestLoadReadsATerminalDefaultRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("default_run = \"terminal\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.DefaultRun != RunTerminal {
		t.Errorf("default run = %q, want terminal", cfg.DefaultRun)
	}
}

// An explicit default_run = "" differs from an omitted key, which expand fills
// in as RunBackground. Only the omitted key passes validation.
func TestLoadRefusesAnExplicitlyEmptyDefaultRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("default_run = \"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Load(path); err == nil {
		t.Fatal("Load accepted an explicit default_run = \"\"")
	}
}

func TestLoadRefusesADefaultRunItDoesNotKnow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("default_run = \"bg\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := Load(path)

	if err == nil {
		t.Fatal("Load accepted default_run = \"bg\"")
	}
	// The temporary path can hold any letters. The test removes it from the
	// message before it searches for the value.
	if message := strings.ReplaceAll(err.Error(), path, ""); !strings.Contains(message, "bg") {
		t.Errorf("error = %q, want it to name the value bg", err)
	}
}

// A Config built without Load has an empty DefaultRun. It has to mean the
// background, which is the value Load fills in.
func TestAnEmptyDefaultRunRunsInTheBackground(t *testing.T) {
	if !(Config{}).RunsInBackground() {
		t.Error("an empty default_run did not run in the background")
	}
	if (Config{DefaultRun: RunTerminal}).RunsInBackground() {
		t.Error("default_run = terminal ran in the background")
	}
}

func TestReviewCodePaths(t *testing.T) {
	cfg := Config{ReviewCodeDir: "/opt/review-code"}

	if want := "/opt/review-code/repos.conf"; cfg.ReposConfPath() != want {
		t.Errorf("repos.conf = %q, want %q", cfg.ReposConfPath(), want)
	}
	if want := "/opt/review-code/.reviews/haacked/docket/pr-7.md"; cfg.NotesPath("haacked", "docket", 7) != want {
		t.Errorf("notes = %q, want %q", cfg.NotesPath("haacked", "docket", 7), want)
	}
	if want := "/opt/review-code/.worktrees/haacked/docket/pr-7"; cfg.WorktreeDir("haacked", "docket", 7) != want {
		t.Errorf("worktree = %q, want %q", cfg.WorktreeDir("haacked", "docket", 7), want)
	}
}

func TestNewPathsMakesARelativeHomeAbsolute(t *testing.T) {
	paths, err := NewPaths("relative/dir")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(paths.Home) {
		t.Errorf("home = %q, want an absolute path: the index stores clone paths, and a relative home resolves against whatever directory docket started in", paths.Home)
	}
	if !strings.HasSuffix(paths.Home, filepath.Join("relative", "dir")) {
		t.Errorf("home = %q, want it to end in the directory that was asked for", paths.Home)
	}
}

func TestNewPathsExpandsALeadingTilde(t *testing.T) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}

	paths, err := NewPaths("~/docket-home")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(userHome, "docket-home"); paths.Home != want {
		t.Errorf("home = %q, want %q", paths.Home, want)
	}
}

// Each of these directories belongs to an agent, not to docket, so each is
// configuration with a default rather than a path docket knows. docket reads the
// codex sessions directory to recover the id of a session it just ran.
func TestAgentDirectoriesAreConfiguration(t *testing.T) {
	for _, tc := range []struct {
		key    string
		field  func(Config) string
		suffix string
	}{
		{key: "codex_sessions_dir", field: func(c Config) string { return c.CodexSessionsDir }, suffix: filepath.Join(".codex", "sessions")},
	} {
		t.Run(tc.key+" defaults to the agent's installed path", func(t *testing.T) {
			cfg, err := Load(filepath.Join(t.TempDir(), "config.toml"))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			got := tc.field(cfg)
			if strings.HasPrefix(got, "~") {
				t.Errorf("%s = %q, want the tilde expanded", tc.key, got)
			}
			if !strings.HasSuffix(got, tc.suffix) {
				t.Errorf("%s = %q, want the agent's installed path", tc.key, got)
			}
		})

		t.Run(tc.key+" from the file wins", func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(tc.key+" = \"/opt/agent/dir\"\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			if got := tc.field(cfg); got != "/opt/agent/dir" {
				t.Errorf("%s = %q, want the configured path", tc.key, got)
			}
		})
	}
}

// docket may start from a shell that already picked the account. An empty value
// is the only one that leaves claude on its default account, because claude
// names its keychain entry differently whenever CLAUDE_CONFIG_DIR is set.
func TestLoadReadsTheClaudeConfigDir(t *testing.T) {
	const automation, personal = "/Users/me/.claude-automation", "/Users/me/.claude-personal"
	for _, tc := range []struct {
		name, body, env, want string
	}{
		{name: "nothing names one", want: ""},
		{name: "the file", body: `claude_config_dir = "` + automation + `"`, want: automation},
		{name: "a tilde in the file", body: `claude_config_dir = "~/.claude-automation"`, want: "~/.claude-automation"},
		{name: "the environment", env: automation, want: automation},
		{name: "the environment under a file without it", body: `github_user = "haacked"`, env: automation, want: automation},
		{name: "the environment under a file that empties it", body: `claude_config_dir = ""`, env: automation, want: automation},
		{name: "a tilde in the environment", env: "~/.claude-automation", want: "~/.claude-automation"},
		{name: "the file over the environment", body: `claude_config_dir = "` + automation + `"`, env: personal, want: automation},
		{name: "claude's own directory in the file", body: `claude_config_dir = "~/.claude/"`, env: personal, want: ""},
		{name: "claude's own directory in the environment", env: "~/.claude", want: "~/.claude"},
		{name: "a path in the file with a trailing slash", body: `claude_config_dir = "` + automation + `/"`, want: automation + "/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("CLAUDE_CONFIG_DIR", tc.env)
			path := filepath.Join(t.TempDir(), "config.toml")
			if tc.body != "" {
				if err := os.WriteFile(path, []byte(tc.body+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			want := tc.want
			if rest, ok := strings.CutPrefix(want, "~/"); ok {
				want = filepath.Join(home, rest)
			}
			if cfg.ClaudeConfigDir != want {
				t.Errorf("claude_config_dir = %q, want %q", cfg.ClaudeConfigDir, want)
			}
		})
	}
}

// docket runs some claude commands in the review's directory and others in its
// own. A relative directory would name a different account for each.
func TestLoadRefusesARelativeClaudeConfigDir(t *testing.T) {
	for name, tc := range map[string]struct{ body, env string }{
		"in the file":        {body: `claude_config_dir = ".claude-work"`},
		"in the environment": {env: ".claude-work"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CLAUDE_CONFIG_DIR", tc.env)
			path := filepath.Join(t.TempDir(), "config.toml")
			if tc.body != "" {
				if err := os.WriteFile(path, []byte(tc.body+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := Load(path); err == nil {
				t.Error("Load accepted a relative claude config dir")
			}
		})
	}
}

func TestClaudeJobsDirIsUnderTheAccountsConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg, err := Load(filepath.Join(t.TempDir(), "config.toml"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	for account, want := range map[string]string{
		"/Users/me/.claude-automation": "/Users/me/.claude-automation/jobs",
		"":                             filepath.Join(home, ".claude", "jobs"),
	} {
		if got := cfg.ClaudeJobsDir(account); got != want {
			t.Errorf("jobs for %q = %q, want %q", account, got, want)
		}
	}
}

// A test that builds its own Config reads no status file from the real home
// directory.
func TestAConfigLoadDidNotFillInHasNoJobsDirForTheDefaultAccount(t *testing.T) {
	if got := (Config{}).ClaudeJobsDir(""); got != "" {
		t.Errorf("jobs = %q, want none", got)
	}
}

func TestClaudeProjectsDirIsUnderTheAccountsConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg, err := Load(filepath.Join(t.TempDir(), "config.toml"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	for account, want := range map[string]string{
		"/Users/me/.claude-automation": "/Users/me/.claude-automation/projects",
		"":                             filepath.Join(home, ".claude", "projects"),
	} {
		if got := cfg.ClaudeProjectsDir(account); got != want {
			t.Errorf("projects for %q = %q, want %q", account, got, want)
		}
	}
}

// A test that builds its own Config reads no transcript from the real home
// directory.
func TestAConfigLoadDidNotFillInHasNoProjectsDirForTheDefaultAccount(t *testing.T) {
	if got := (Config{}).ClaudeProjectsDir(""); got != "" {
		t.Errorf("projects = %q, want none", got)
	}
}

// claude keeps the default account's login in ~/.claude.json, beside ~/.claude
// rather than inside it.
func TestClaudeLoginFileOfTheDefaultAccountIsInTheHomeDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg, err := Load(filepath.Join(t.TempDir(), "config.toml"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	for account, want := range map[string]string{
		"/Users/me/.claude-automation": "/Users/me/.claude-automation/.claude.json",
		"":                             filepath.Join(home, ".claude.json"),
	} {
		if got := cfg.ClaudeLoginFile(account); got != want {
			t.Errorf("login file for %q = %q, want %q", account, got, want)
		}
	}
}

// A test that builds its own Config reads no login from the real home
// directory.
func TestAConfigLoadDidNotFillInHasNoLoginFileForTheDefaultAccount(t *testing.T) {
	if got := (Config{}).ClaudeLoginFile(""); got != "" {
		t.Errorf("login file = %q, want none", got)
	}
}

// claude looks up a different login whenever CLAUDE_CONFIG_DIR is set, even to
// ~/.claude. A fallback that names claude's own directory therefore has to run
// with the variable unset, which docket writes as "".
func TestLoadReadsTheClaudeFallbackConfigDirs(t *testing.T) {
	for _, tc := range []struct {
		name string
		// entry is the TOML string for the one fallback. A {home} in it is the
		// test's home directory.
		entry string
		// want is the account Load reads. A {home} in it is the test's home
		// directory.
		want string
	}{
		{name: "an absolute directory", entry: "/opt/claude-work", want: "/opt/claude-work"},
		{name: "a tilde", entry: "~/.claude-automation", want: "{home}/.claude-automation"},
		{name: "an empty entry", entry: "", want: ""},
		{name: "claude's directory with a tilde", entry: "~/.claude", want: ""},
		{name: "claude's directory with a tilde and a trailing slash", entry: "~/.claude/", want: ""},
		{name: "claude's directory in full", entry: "{home}/.claude", want: ""},
		{name: "claude's directory in full with a trailing slash", entry: "{home}/.claude/", want: ""},
		{name: "claude's directory with a dot segment", entry: "~/./.claude", want: ""},
		{name: "a directory beside claude's", entry: "~/.claude-work", want: "{home}/.claude-work"},
		{name: "a directory inside claude's", entry: "~/.claude/work", want: "{home}/.claude/work"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			path := filepath.Join(t.TempDir(), "config.toml")
			entry := strings.ReplaceAll(tc.entry, "{home}", home)
			if err := os.WriteFile(path, []byte(`claude_fallback_config_dirs = ["`+entry+`"]`+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			want := []string{strings.ReplaceAll(tc.want, "{home}", home)}
			if !slices.Equal(cfg.ClaudeFallbackConfigDirs, want) {
				t.Errorf("claude_fallback_config_dirs = %q, want %q", cfg.ClaudeFallbackConfigDirs, want)
			}
		})
	}
}

func TestLoadKeepsTheOrderOfTheClaudeFallbackConfigDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(t.TempDir(), "config.toml")
	body := `claude_fallback_config_dirs = ["~/.claude-work", "~/.claude", "/opt/claude-team"]` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	want := []string{filepath.Join(home, ".claude-work"), "", "/opt/claude-team"}
	if !slices.Equal(cfg.ClaudeFallbackConfigDirs, want) {
		t.Errorf("claude_fallback_config_dirs = %q, want %q", cfg.ClaudeFallbackConfigDirs, want)
	}
}

// docket runs some claude commands in the review's directory and others in its
// own. A relative directory would name a different account for each.
func TestLoadRefusesARelativeClaudeFallbackConfigDir(t *testing.T) {
	for _, entry := range []string{
		".claude-work",
		"claude-work/",
		"./.claude",
		"../.claude",
		"~other/.claude",
	} {
		t.Run(entry, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			path := filepath.Join(t.TempDir(), "config.toml")
			body := `claude_fallback_config_dirs = ["/opt/claude-work", "` + entry + `"]` + "\n"
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}

			if _, err := Load(path); err == nil {
				t.Errorf("Load accepted the relative fallback %q", entry)
			}
		})
	}
}

func TestClaudeAccountsPutTheConfigDirFirstAndNameEachAccountOnce(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configDir string
		fallbacks []string
		want      []string
	}{
		{name: "the default account alone", configDir: "", want: []string{""}},
		{name: "a named account alone", configDir: "/a", want: []string{"/a"}},
		{name: "fallbacks in order", configDir: "/a", fallbacks: []string{"/b", "", "/c"}, want: []string{"/a", "/b", "", "/c"}},
		{name: "repeats dropped", configDir: "/a", fallbacks: []string{"", "/a", "/b", ""}, want: []string{"/a", "", "/b"}},
		{name: "the default account first", configDir: "", fallbacks: []string{"/a", "", "/b"}, want: []string{"", "/a", "/b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{ClaudeConfigDir: tc.configDir, ClaudeFallbackConfigDirs: tc.fallbacks}

			if got := cfg.ClaudeAccounts(); !slices.Equal(got, tc.want) {
				t.Errorf("accounts = %q, want %q", got, tc.want)
			}
		})
	}
}

// The setup the rotation was built for: docket starts under an automation
// account and falls back to the default account.
func TestClaudeAccountsFromALoadedConfig(t *testing.T) {
	const automation = "/Users/me/.claude-automation"
	for _, tc := range []struct {
		name, body, env string
		want            []string
	}{
		{
			name: "the account from the environment",
			body: `claude_fallback_config_dirs = ["~/.claude"]`,
			env:  automation,
			want: []string{automation, ""},
		},
		{
			name: "the account from the file",
			body: `claude_config_dir = "` + automation + `"` + "\n" + `claude_fallback_config_dirs = ["~/.claude"]`,
			want: []string{automation, ""},
		},
		{
			name: "a fallback that repeats the default account",
			body: `claude_fallback_config_dirs = ["~/.claude", "` + automation + `"]`,
			want: []string{"", automation},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("CLAUDE_CONFIG_DIR", tc.env)
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(tc.body+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			if got := cfg.ClaudeAccounts(); !slices.Equal(got, tc.want) {
				t.Errorf("accounts = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSaveKeyKeepsTheOtherKeysAsTheFileHasThem(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("review_code_dir = \"~/skills/review-code\"\ngithub_user = \"haacked\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := SaveKey(path, "teams", []string{"PostHog/team-feature-flags"}); err != nil {
		t.Fatalf("SaveKey: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`review_code_dir = "~/skills/review-code"`, `github_user = "haacked"`, `teams = ["PostHog/team-feature-flags"]`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("config.toml is missing %s:\n%s", want, data)
		}
	}
	if strings.Contains(string(data), "default_run") {
		t.Errorf("config.toml gained a default the file left out:\n%s", data)
	}
}

func TestSaveKeyCreatesAMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")

	if err := SaveKey(path, "teams", []string{"o/a"}); err != nil {
		t.Fatalf("SaveKey: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.Teams, []string{"o/a"}) {
		t.Errorf("teams = %v, want [o/a]", cfg.Teams)
	}
}

func TestSaveKeyRefusesAFileItCannotParse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("teams = ["), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := SaveKey(path, "teams", []string{"o/a"}); err == nil {
		t.Error("SaveKey rewrote a config.toml it could not parse")
	}
}

// claude keeps a named dir's credentials inside it, and the default account's
// inside ~/.claude, unlike the login.
func TestClaudeCredentialsFileIsInsideTheConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg, err := Load(filepath.Join(t.TempDir(), "config.toml"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	for account, want := range map[string]string{
		"/Users/me/.claude-automation": "/Users/me/.claude-automation/.credentials.json",
		"":                             filepath.Join(home, ".claude", ".credentials.json"),
	} {
		if got := cfg.ClaudeCredentialsFile(account); got != want {
			t.Errorf("credentials file for %q = %q, want %q", account, got, want)
		}
	}
}

// A test that builds its own Config reads no credentials from the real home
// directory.
func TestAConfigLoadDidNotFillInHasNoCredentialsFileForTheDefaultAccount(t *testing.T) {
	if got := (Config{}).ClaudeCredentialsFile(""); got != "" {
		t.Errorf("credentials file = %q, want none", got)
	}
}

// fileState holds config.toml's bytes and mtime.
type fileState struct {
	data    string
	modTime time.Time
}

// pinnedFile sets the file's mtime an hour back, so a rewrite in the same
// clock tick still moves it.
func pinnedFile(t *testing.T, body string) (string, fileState) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
	return path, stateOf(t, path)
}

func stateOf(t *testing.T, path string) fileState {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fileState{data: string(data), modTime: info.ModTime()}
}

func TestUpdateKeysSetsSeveralKeysAndKeepsTheOthers(t *testing.T) {
	isolate(t, "")
	path, _ := pinnedFile(t, "github_user = \"haacked\"\nclaude_config_dir = \"/opt/a\"\nteams = [\"o/t\"]\n")
	calls := 0

	err := UpdateKeys(path, func(values map[string]any) (bool, error) {
		calls++
		values["claude_config_dir"] = "/opt/b"
		values["claude_fallback_config_dirs"] = []string{"/opt/a"}
		return true, nil
	})

	if err != nil {
		t.Fatalf("UpdateKeys: %v", err)
	}
	if calls != 1 {
		t.Errorf("change ran %d times, want once", calls)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/opt/b", "/opt/a"}; !slices.Equal(cfg.ClaudeAccounts(), want) {
		t.Errorf("accounts = %q, want %q", cfg.ClaudeAccounts(), want)
	}
	if cfg.GitHubUser != "haacked" || !slices.Equal(cfg.Teams, []string{"o/t"}) {
		t.Errorf("github_user, teams = %q, %q, want both kept", cfg.GitHubUser, cfg.Teams)
	}
}

// change sees the keys as the file spells them. A default the file leaves out
// is not among them, so the rewrite does not add it.
func TestUpdateKeysHandsChangeTheKeysAsWritten(t *testing.T) {
	isolate(t, "")
	path, _ := pinnedFile(t, "claude_config_dir = \"~/.claude-work\"\n")
	var seen map[string]any

	err := UpdateKeys(path, func(values map[string]any) (bool, error) {
		seen = values
		return false, nil
	})

	if err != nil {
		t.Fatalf("UpdateKeys: %v", err)
	}
	if seen["claude_config_dir"] != "~/.claude-work" {
		t.Errorf("claude_config_dir = %v, want the tilde spelling", seen["claude_config_dir"])
	}
	for _, key := range []string{"default_run", "review_code_dir", "default_engine"} {
		if _, ok := seen[key]; ok {
			t.Errorf("change saw %s, which the file leaves out", key)
		}
	}
}

func TestUpdateKeysWritesNothingWhenChangeDeclines(t *testing.T) {
	for name, change := range map[string]func(map[string]any) (bool, error){
		"false": func(values map[string]any) (bool, error) {
			values["claude_config_dir"] = "/opt/b"
			return false, nil
		},
		"an error": func(values map[string]any) (bool, error) {
			values["claude_config_dir"] = "/opt/b"
			return true, errors.New("refused")
		},
	} {
		t.Run(name, func(t *testing.T) {
			path, before := pinnedFile(t, "claude_config_dir = \"/opt/a\"\n")

			_ = UpdateKeys(path, change)

			if after := stateOf(t, path); after != before {
				t.Errorf("config.toml changed: %+v, want %+v", after, before)
			}
		})
	}
}

func TestUpdateKeysReturnsTheErrorChangeReturns(t *testing.T) {
	path, _ := pinnedFile(t, "claude_config_dir = \"/opt/a\"\n")
	refused := errors.New("refused")

	err := UpdateKeys(path, func(map[string]any) (bool, error) { return true, refused })

	if !errors.Is(err, refused) {
		t.Errorf("error = %v, want %v", err, refused)
	}
}

func TestUpdateKeysCreatesNoFileWhenChangeDeclines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")

	if err := UpdateKeys(path, func(map[string]any) (bool, error) { return false, nil }); err != nil {
		t.Fatalf("UpdateKeys: %v", err)
	}

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("stat = %v, want no config.toml", err)
	}
}

func TestUpdateKeysRefusesAFileItCannotParse(t *testing.T) {
	path, before := pinnedFile(t, "teams = [")
	called := false

	err := UpdateKeys(path, func(map[string]any) (bool, error) {
		called = true
		return true, nil
	})

	if err == nil {
		t.Error("UpdateKeys accepted a config.toml it could not parse")
	}
	if called {
		t.Error("change ran on a file UpdateKeys could not parse")
	}
	if after := stateOf(t, path); after != before {
		t.Errorf("config.toml changed: %+v, want %+v", after, before)
	}
}

// The rename leaves no temporary file beside config.toml.
func TestUpdateKeysLeavesOnlyConfigTomlBehind(t *testing.T) {
	path, _ := pinnedFile(t, "github_user = \"haacked\"\n")

	if err := UpdateKeys(path, func(values map[string]any) (bool, error) {
		values["claude_config_dir"] = "/opt/a"
		return true, nil
	}); err != nil {
		t.Fatalf("UpdateKeys: %v", err)
	}

	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.toml" {
		t.Errorf("directory holds %v, want config.toml alone", entries)
	}
}

func TestUpdateKeysHoldsOffASecondUpdateUntilTheFirstWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("github_user = \"haacked\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	second := make(chan error, 1)
	ran := make(chan struct{})
	err := UpdateKeys(path, func(values map[string]any) (bool, error) {
		// flock conflicts between two open descriptions of the directory, as it
		// does between two processes. A lock local to this process would not.
		dir, err := os.Open(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		defer dir.Close()
		if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Errorf("flock on the config directory = %v, want it held by UpdateKeys", err)
		}
		go func() {
			second <- UpdateKeys(path, func(values map[string]any) (bool, error) {
				close(ran)
				values["teams"] = []string{"PostHog/b"}
				return true, nil
			})
		}()
		select {
		case <-ran:
			t.Error("a second UpdateKeys read config.toml before the first wrote it")
		case <-time.After(100 * time.Millisecond):
		}
		values["default_repo"] = "PostHog/a"
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PostHog/a", "PostHog/b"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("config.toml = %q, want both updates, %q missing", data, want)
		}
	}
}

func TestUpdateKeysWritesThroughASymlinkedConfig(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "shared.toml")
	if err := os.WriteFile(target, []byte("github_user = \"haacked\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config.toml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	if err := UpdateKeys(link, func(values map[string]any) (bool, error) {
		values["default_repo"] = "PostHog/posthog"
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("config.toml is no longer a symlink: %v, %v", info, err)
	}
	if data, _ := os.ReadFile(target); !strings.Contains(string(data), "PostHog/posthog") {
		t.Errorf("target = %q, want the update", data)
	}
}

func TestUpdateKeysRefusesADanglingSymlink(t *testing.T) {
	link := filepath.Join(t.TempDir(), "config.toml")
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing.toml"), link); err != nil {
		t.Fatal(err)
	}

	err := UpdateKeys(link, func(values map[string]any) (bool, error) {
		values["default_repo"] = "PostHog/posthog"
		return true, nil
	})

	if err == nil {
		t.Error("UpdateKeys wrote through a symlink whose target is missing")
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("config.toml is no longer a symlink: %v, %v", info, err)
	}
}

func TestUpdateKeysKeepsTheFilesMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("github_user = \"haacked\"\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}

	if err := UpdateKeys(path, func(values map[string]any) (bool, error) {
		values["default_repo"] = "PostHog/posthog"
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, %v, want 0640", info.Mode().Perm(), err)
	}
}

// toml fills a field from a key in any case, in the order Go iterates a map,
// so a key set twice in different case would pick one value at random.
func TestParseRefusesAKeySetTwiceInDifferentCase(t *testing.T) {
	isolate(t, "")
	body := "claude_config_dir = \"/a\"\nCLAUDE_CONFIG_DIR = \"/b\"\n"

	_, err := Parse("config.toml", []byte(body))

	if err == nil || !strings.Contains(err.Error(), "CLAUDE_CONFIG_DIR") || !strings.Contains(err.Error(), "claude_config_dir") {
		t.Errorf("Parse = %v, want a refusal that names both spellings", err)
	}
}

func TestUpdateKeysRefusesAKeySetTwiceInDifferentCase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("teams = [\"a\"]\nTeams = [\"b\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := UpdateKeys(path, func(values map[string]any) (bool, error) { return true, nil })

	if err == nil {
		t.Error("UpdateKeys rewrote a config.toml that sets teams twice")
	}
}

func TestSaveKeyReplacesAKeyTheFileSpellsInAnotherCase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("Teams = [\"org/one\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := SaveKey(path, "teams", []string{"org/two"}); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load after the save: %v", err)
	}
	if !slices.Equal(cfg.Teams, []string{"org/two"}) {
		t.Errorf("teams = %q, want the saved org/two", cfg.Teams)
	}
}

func TestUpdateKeysRefusesAChangeThatSetsAKeyTwice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("teams = [\"a\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)

	err := UpdateKeys(path, func(values map[string]any) (bool, error) {
		values["Teams"] = []string{"b"}
		return true, nil
	})

	if err == nil {
		t.Error("UpdateKeys wrote a config.toml that sets teams twice")
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Errorf("config.toml = %q, want it unchanged", after)
	}
}

// toml matches a key to a field through strings.EqualFold, which folds the
// long s (U+017F) to s, while strings.ToLower keeps the two apart.
func TestParseRefusesAKeyTwiceUnderUnicodeFolding(t *testing.T) {
	isolate(t, "")
	body := "claude_fallback_config_dirs = [\"/b\"]\n\"claude_fallback_config_dir\u017f\" = [\"/c\"]\n"

	if _, err := Parse("config.toml", []byte(body)); err == nil {
		t.Error("Parse read a fallback list spelled twice")
	}
}

func TestParseIgnoresTablesThatSetNoDocketKey(t *testing.T) {
	isolate(t, "")
	body := "claude_config_dir = \"/a\"\n[Work]\nx = 1\n[work]\nx = 2\n"

	cfg, err := Parse("config.toml", []byte(body))

	if err != nil || cfg.ClaudeConfigDir != "/a" {
		t.Errorf("Parse = %q, %v, want /a", cfg.ClaudeConfigDir, err)
	}
}

// statInfo is a FileInfo for a file with mode and group gid.
type statInfo struct {
	os.FileInfo
	mode fs.FileMode
	gid  uint32
}

func (s statInfo) Mode() fs.FileMode { return s.mode }
func (s statInfo) Sys() any          { return &syscall.Stat_t{Gid: s.gid} }

func TestKeepModeGivesNoGroupAccessUnderAnotherGroup(t *testing.T) {
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	foreign := uint32(54321)
	for slices.Contains(groups, int(foreign)) {
		foreign++
	}
	f, err := os.CreateTemp(t.TempDir(), "keep")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	if err := keepMode(f, statInfo{mode: 0o664, gid: foreign}); err != nil {
		t.Fatal(err)
	}

	if info, err := f.Stat(); err != nil || info.Mode().Perm() != 0o604 {
		t.Errorf("mode = %v, %v, want 0604 with the group bits dropped", info.Mode().Perm(), err)
	}
}
