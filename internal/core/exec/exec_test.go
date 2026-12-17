package exec

import (
	"context"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStringShowsDirectoryScrubbedEnvironmentAndQuoting(t *testing.T) {
	spec := CommandSpec{
		Path:  "codex",
		Args:  []string{"-C", "/tmp/x", "$review-code https://example.com/pull/1 --draft"},
		Dir:   "/tmp/x",
		Unset: []string{"CLAUDECODE", "CLAUDE_CONFIG_DIR"},
	}

	got := spec.String()
	want := "[/tmp/x] env -u CLAUDECODE -u CLAUDE_CONFIG_DIR codex -C /tmp/x '$review-code https://example.com/pull/1 --draft'"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// A user pastes Shell into a shell, so it leaves out the bracketed directory.
func TestShellIsStringWithoutTheDirectory(t *testing.T) {
	spec := CommandSpec{Path: "claude", Args: []string{"--settings", `{"a":false}`}, Dir: "/tmp/x", Unset: []string{"CLAUDE_CONFIG_DIR"}}

	want := `env -u CLAUDE_CONFIG_DIR claude --settings '{"a":false}'`
	if got := spec.Shell(); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if got := spec.String(); got != "[/tmp/x] "+want {
		t.Errorf("String() = %s, want the directory in brackets before %s", got, want)
	}
}

func TestStringPutsTheUnsetsBeforeTheAssignments(t *testing.T) {
	spec := CommandSpec{
		Path:  "claude",
		Args:  []string{"agents", "--json", "--all"},
		Unset: []string{"CLAUDECODE"},
		Set:   []string{"CLAUDE_CONFIG_DIR=/Users/me/.claude-automation"},
	}

	got := spec.String()
	want := "env -u CLAUDECODE CLAUDE_CONFIG_DIR=/Users/me/.claude-automation claude agents --json --all"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestStringQuotesAnAssignedValue(t *testing.T) {
	spec := CommandSpec{Path: "claude", Args: []string{"stop", "6d681a76"}, Set: []string{"CLAUDE_CONFIG_DIR=/Users/me/Claude Accounts/work"}}

	got := spec.String()
	want := "env CLAUDE_CONFIG_DIR='/Users/me/Claude Accounts/work' claude stop 6d681a76"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// A user pastes Shell into a shell. Each word has to reach the program as the
// spec holds it.
func TestShellWordsReachTheProgramUnchanged(t *testing.T) {
	tests := []struct {
		name string
		word string
		want string
	}{
		{"a plain path", "/Users/me/.claude-automation", "/Users/me/.claude-automation"},
		{"every safe punctuation mark", "a_b@c%d+e=f:g,h.i/j-k", "a_b@c%d+e=f:g,h.i/j-k"},
		{"a flag", "--setting-sources", "--setting-sources"},
		{"the empty string", "", `''`},
		{"a backslash", `/tmp/Claude\Work`, `'/tmp/Claude\Work'`},
		{"a trailing backslash", `a\`, `'a\'`},
		{"a star", "*", `'*'`},
		{"a question mark", "/tmp/a?", `'/tmp/a?'`},
		{"brackets", "/tmp/[ab]", `'/tmp/[ab]'`},
		{"a semicolon", "a;b", `'a;b'`},
		{"an ampersand", "a&b", `'a&b'`},
		{"a pipe", "a|b", `'a|b'`},
		{"a less-than sign", "a<b", `'a<b'`},
		{"a greater-than sign", "a>b", `'a>b'`},
		{"parentheses", "a(b)", `'a(b)'`},
		{"a backtick", "a`id`", "'a`id`'"},
		{"an exclamation mark", "a!b", `'a!b'`},
		{"a leading hash", "#a", `'#a'`},
		{"a leading tilde", "~/x", `'~/x'`},
		{"braces", "{a,b}", `'{a,b}'`},
		{"a dollar sign", "$HOME", `'$HOME'`},
		{"a space", "a b", `'a b'`},
		{"a tab", "a\tb", "'a\tb'"},
		{"a newline", "a\nb", "'a\nb'"},
		{"a double quote", `{"a":false}`, `'{"a":false}'`},
		{"a single quote", "it's", `'it'\''s'`},
		{"a letter outside ASCII", "/tmp/é", `'/tmp/é'`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			arg := CommandSpec{Path: "printf", Args: []string{"%s", tt.word}}
			if got, want := arg.Shell(), "printf %s "+tt.want; got != want {
				t.Errorf("Shell() = %s, want %s", got, want)
			}
			if got := sh(t, arg.Shell()); got != tt.word {
				t.Errorf("sh passes the argument %q, want %q", got, tt.word)
			}

			set := CommandSpec{Path: "printenv", Args: []string{"V"}, Set: []string{"V=" + tt.word}}
			if got, want := set.Shell(), "env V="+tt.want+" printenv V"; got != want {
				t.Errorf("Shell() = %s, want %s", got, want)
			}
			if got := sh(t, set.Shell()); got != tt.word+"\n" {
				t.Errorf("sh assigns %q, want %q", got, tt.word)
			}

			// A Path with = is quoted whatever its bytes, because a shell reads it as an assignment.
			path := tt.want
			if strings.Contains(tt.word, "=") {
				path = "'" + tt.word + "'"
			}
			words := CommandSpec{Path: tt.word, Unset: []string{tt.word}, Set: []string{tt.word + "=v"}}
			if got, want := words.Shell(), "env -u "+tt.want+" "+tt.want+"=v "+path; got != want {
				t.Errorf("Shell() = %s, want %s", got, want)
			}
		})
	}
}

// The shell reads a reserved word or an assignment in the command position as
// syntax, so Shell quotes such a Path even though its bytes are safe.
func TestShellRunsAProgramWhoseNameLooksLikeShellSyntax(t *testing.T) {
	for _, path := range []string{"claude", "if", "done", "time", "A=b", "it's=b"} {
		t.Run(path, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, path), []byte("#!/bin/sh\necho ran\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := osexec.Command("/bin/sh", "-c", CommandSpec{Path: path}.Shell())
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + dir}
			out, err := cmd.CombinedOutput()
			if err != nil || string(out) != "ran\n" {
				t.Errorf("sh -c %s printed %q (%v), want the program to run", CommandSpec{Path: path}.Shell(), out, err)
			}
		})
	}
}

func sh(t *testing.T, line string) string {
	t.Helper()
	// A word that the line fails to quote can redirect output into a file, so the
	// shell runs in a directory the test throws away.
	cmd := osexec.Command("/bin/sh", "-c", line)
	cmd.Dir = t.TempDir()
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("sh -c %s: %v", line, err)
	}
	return string(out)
}

func TestStringWithNothingToChangeInTheEnvironmentHasNoEnvPrefix(t *testing.T) {
	spec := CommandSpec{Path: "claude", Args: []string{"stop", "6d681a76"}}

	if got := spec.String(); got != "claude stop 6d681a76" {
		t.Errorf("got %s, want the command alone", got)
	}
}

// docket may run with another account's CLAUDE_CONFIG_DIR exported. The child
// has to see only the value the spec assigns.
func TestEnvReplacesAVariableTheSpecAssigns(t *testing.T) {
	spec := CommandSpec{Set: []string{"CLAUDE_CONFIG_DIR=/Users/me/.claude-automation"}}

	got := spec.Env([]string{"CLAUDE_CONFIG_DIR=/elsewhere", "CLAUDE_CONFIG_DIR_OLD=/o", "HOME=/h"})

	want := []string{"CLAUDE_CONFIG_DIR_OLD=/o", "HOME=/h", "CLAUDE_CONFIG_DIR=/Users/me/.claude-automation"}
	if !slices.Equal(got, want) {
		t.Errorf("env = %v, want %v", got, want)
	}
}

func TestEnvAddsAnAssignedVariableTheEnvironmentLacks(t *testing.T) {
	spec := CommandSpec{Set: []string{"CLAUDE_CONFIG_DIR=/Users/me/.claude-automation"}}

	got := spec.Env([]string{"HOME=/h"})

	want := []string{"HOME=/h", "CLAUDE_CONFIG_DIR=/Users/me/.claude-automation"}
	if !slices.Equal(got, want) {
		t.Errorf("env = %v, want %v", got, want)
	}
}

func TestEnvUnsetsAndAssignsTogether(t *testing.T) {
	spec := CommandSpec{Unset: []string{"CLAUDECODE"}, Set: []string{"CLAUDE_CONFIG_DIR=/Users/me/.claude-automation"}}

	got := spec.Env([]string{"CLAUDECODE=1", "CLAUDE_CONFIG_DIR=/elsewhere", "HOME=/h"})

	want := []string{"HOME=/h", "CLAUDE_CONFIG_DIR=/Users/me/.claude-automation"}
	if !slices.Equal(got, want) {
		t.Errorf("env = %v, want %v", got, want)
	}
}

func TestRealRunsTheCommandWithTheAssignedVariables(t *testing.T) {
	t.Setenv("DOCKET_EXEC_TEST", "from the parent")
	spec := CommandSpec{
		Path: "sh",
		Args: []string{"-c", `printf %s "$DOCKET_EXEC_TEST"`},
		Set:  []string{"DOCKET_EXEC_TEST=from the spec"},
	}

	res, err := Real{}.Run(context.Background(), spec)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Stdout != "from the spec" {
		t.Errorf("stdout = %q, want the value the spec assigns", res.Stdout)
	}
}

func TestEnvRemovesOnlyTheNamedVariables(t *testing.T) {
	spec := CommandSpec{Unset: []string{"CLAUDECODE"}}

	got := spec.Env([]string{"PATH=/bin", "CLAUDECODE=1", "CLAUDECODE_EXTRA=1"})

	if len(got) != 2 {
		t.Fatalf("env = %v, want two entries", got)
	}
	for _, kv := range got {
		if kv == "CLAUDECODE=1" {
			t.Error("CLAUDECODE survived")
		}
	}
}

func TestEnvLeavesTheEnvironmentAloneWithNothingToUnset(t *testing.T) {
	environ := []string{"PATH=/bin"}
	if got := (CommandSpec{}).Env(environ); len(got) != 1 || got[0] != "PATH=/bin" {
		t.Errorf("env = %v, want it unchanged", got)
	}
}

func TestRealRunsACommand(t *testing.T) {
	res, err := Real{}.Run(context.Background(), CommandSpec{Path: "echo", Args: []string{"hello"}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if strings.TrimSpace(res.Stdout) != "hello" {
		t.Errorf("stdout = %q", res.Stdout)
	}
}

// A browser that xdg-open or $BROWSER runs in the foreground is still running
// when the window closes. That counts as launched.
func TestStartCountsACommandStillRunningAsLaunched(t *testing.T) {
	began := time.Now()

	if err := start(CommandSpec{Path: "sleep", Args: []string{"5"}}, 200*time.Millisecond); err != nil {
		t.Fatalf("start: %v", err)
	}

	if waited := time.Since(began); waited > 2*time.Second {
		t.Errorf("start took %s, want it to return when the window closes", waited)
	}
}

// xdg-open with no handler, or a $BROWSER naming a missing program, starts
// and then exits non-zero at once.
func TestStartReportsACommandThatFailsStraightAway(t *testing.T) {
	err := start(CommandSpec{Path: "sh", Args: []string{"-c", "exit 3"}}, 5*time.Second)

	if err == nil || !strings.Contains(err.Error(), "exited 3") {
		t.Errorf("start = %v, want the exit code reported", err)
	}
}

func TestStartReturnsOnceTheCommandSucceeds(t *testing.T) {
	began := time.Now()

	if err := start(CommandSpec{Path: "true"}, 5*time.Second); err != nil {
		t.Fatalf("start: %v", err)
	}

	if waited := time.Since(began); waited > 2*time.Second {
		t.Errorf("start took %s, want it to return when the command exits", waited)
	}
}

func TestRealStartReportsAMissingCommand(t *testing.T) {
	if err := (Real{}).Start(CommandSpec{Path: "docket-no-such-command"}); err == nil {
		t.Error("Start succeeded, want the missing command reported")
	}
}

func TestRealReportsTheExitCode(t *testing.T) {
	res, err := Real{}.Run(context.Background(), CommandSpec{Path: "false"})
	if err == nil {
		t.Fatal("Run succeeded, want a failure")
	}
	if res.ExitCode != 1 {
		t.Errorf("exit code = %d, want 1", res.ExitCode)
	}
}

func TestFakeMatchesOnTheRenderedCommand(t *testing.T) {
	fake := &Fake{Results: map[string]Result{"pr view": {Stdout: "{}"}}, Default: Result{Stdout: "fallback"}}

	res, _ := fake.Run(context.Background(), CommandSpec{Path: "gh", Args: []string{"pr", "view", "7"}})
	if res.Stdout != "{}" {
		t.Errorf("stdout = %q, want the canned result", res.Stdout)
	}

	res, _ = fake.Run(context.Background(), CommandSpec{Path: "gh", Args: []string{"issue", "list"}})
	if res.Stdout != "fallback" {
		t.Errorf("stdout = %q, want the default", res.Stdout)
	}
	if len(fake.Lines()) != 2 {
		t.Errorf("recorded %d calls, want 2", len(fake.Lines()))
	}
}
