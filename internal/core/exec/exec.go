// Package exec describes a command to run and the ways docket runs one. Core
// packages build CommandSpecs. Only internal/tui hands one to the terminal.
package exec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	osexec "os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// CommandSpec is one command, complete enough to run or to print.
type CommandSpec struct {
	Path  string
	Args  []string
	Dir   string
	Unset []string
	// Set holds NAME=value entries. Each replaces any inherited value of NAME.
	Set []string
}

func (s CommandSpec) String() string {
	if s.Dir == "" {
		return s.Shell()
	}
	return fmt.Sprintf("[%s] %s", s.Dir, s.Shell())
}

// Shell is the command as a line a shell runs, without the directory that
// String puts in brackets.
func (s CommandSpec) Shell() string {
	var b strings.Builder
	if len(s.Unset) > 0 || len(s.Set) > 0 {
		b.WriteString("env")
		for _, name := range s.Unset {
			fmt.Fprintf(&b, " -u %s", quote(name))
		}
		for _, kv := range s.Set {
			name, value, _ := strings.Cut(kv, "=")
			fmt.Fprintf(&b, " %s=%s", quote(name), quote(value))
		}
		b.WriteByte(' ')
	}
	b.WriteString(quoteCommand(s.Path))
	for _, arg := range s.Args {
		fmt.Fprintf(&b, " %s", quote(arg))
	}
	return b.String()
}

// quoteCommand returns path as the word a shell runs as a program. A shell reads
// a reserved word or a NAME=value word in that position as syntax, so such a
// path is quoted even when quote would leave it bare.
func quoteCommand(path string) string {
	if strings.Contains(path, "=") || slices.Contains(reservedWords, path) {
		return singleQuote(path)
	}
	return quote(path)
}

var reservedWords = []string{"case", "coproc", "do", "done", "elif", "else", "esac", "fi", "for", "function", "if", "in", "select", "then", "time", "until", "while"}

// quote returns arg as one shell word. A shell reads every byte of bare as
// itself, so only a word made of those bytes prints without quotes.
func quote(arg string) string {
	const bare = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-"
	if arg != "" && strings.Trim(arg, bare) == "" {
		return arg
	}
	return singleQuote(arg)
}

func singleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Env returns the environment for the spec: the given environment minus the
// names in Unset and the names Set assigns, followed by the entries in Set.
func (s CommandSpec) Env(environ []string) []string {
	if len(s.Unset) == 0 && len(s.Set) == 0 {
		return environ
	}
	drop := slices.Clone(s.Unset)
	for _, kv := range s.Set {
		name, _, _ := strings.Cut(kv, "=")
		drop = append(drop, name)
	}
	out := make([]string, 0, len(environ)+len(s.Set))
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(drop, name) {
			out = append(out, kv)
		}
	}
	return append(out, s.Set...)
}

// Result is what a finished command produced.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// Runner runs a command and captures its output. A command that needs the
// terminal does not go through a Runner: internal/tui hands it to Bubble Tea,
// which is also where a dry run is stopped, since most of what a dry run must not
// do never reaches a Runner.
//
// Start launches a command that may outlive its caller, such as a browser. It
// reports a command that fails within a short window and otherwise counts the
// command as launched. Its output goes to /dev/null.
type Runner interface {
	Run(ctx context.Context, spec CommandSpec) (Result, error)
	Start(spec CommandSpec) error
}

// Real runs commands.
type Real struct{}

func (Real) Run(ctx context.Context, spec CommandSpec) (Result, error) {
	cmd := osexec.CommandContext(ctx, spec.Path, spec.Args...)
	cmd.Dir = spec.Dir
	cmd.Env = spec.Env(os.Environ())
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	res := Result{Stdout: stdout.String(), Stderr: stderr.String()}
	var exitErr *osexec.ExitError
	if errors.As(err, &exitErr) {
		res.ExitCode = exitErr.ExitCode()
		return res, fmt.Errorf("%s exited %d: %s", spec.Path, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		return res, fmt.Errorf("run %s: %w", spec.Path, err)
	}
	return res, nil
}

// startWindow is how long Start waits for a command that fails at once.
// xdg-open with no handler and a $BROWSER that names a missing program both
// exit non-zero well inside it.
const startWindow = 2 * time.Second

func (Real) Start(spec CommandSpec) error {
	return start(spec, startWindow)
}

// start captures no output on purpose. Go reads a captured stream until every
// process holding the pipe closes it. xdg-open and a $BROWSER command can run
// the browser in the foreground, and the browser inherits the pipe, so a
// captured command would not finish until the user quit the browser.
func start(spec CommandSpec, window time.Duration) error {
	cmd := osexec.Command(spec.Path, spec.Args...)
	cmd.Dir = spec.Dir
	cmd.Env = spec.Env(os.Environ())
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", spec.Path, err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timer := time.NewTimer(window)
	defer timer.Stop()
	select {
	case err := <-done:
		var exitErr *osexec.ExitError
		if errors.As(err, &exitErr) {
			return fmt.Errorf("%s exited %d", spec.Path, exitErr.ExitCode())
		}
		if err != nil {
			return fmt.Errorf("run %s: %w", spec.Path, err)
		}
		return nil
	case <-timer.C:
		return nil
	}
}

// Fake records calls and replays canned results. It looks a result up by the
// lexically first key that appears anywhere in the rendered command line. Map
// iteration is randomized, so the keys are sorted before matching: two keys that
// both match one command line would otherwise pick a winner per run.
//
// Run takes a lock because detection reads the pull request and its reviews at
// the same time.
type Fake struct {
	Calls   []CommandSpec
	Results map[string]Result
	Errs    map[string]error
	Default Result

	mu sync.Mutex
}

func (f *Fake) Run(_ context.Context, spec CommandSpec) (Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, spec)
	line := spec.String()
	for _, key := range slices.Sorted(maps.Keys(f.Errs)) {
		if strings.Contains(line, key) {
			return f.Results[key], f.Errs[key]
		}
	}
	for _, key := range slices.Sorted(maps.Keys(f.Results)) {
		if strings.Contains(line, key) {
			return f.Results[key], nil
		}
	}
	return f.Default, nil
}

// Start records the call alongside Run's and fails the same way Run would.
func (f *Fake) Start(spec CommandSpec) error {
	_, err := f.Run(context.Background(), spec)
	return err
}

// Lines returns every recorded call, for assertions.
func (f *Fake) Lines() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.Calls))
	for _, c := range f.Calls {
		out = append(out, c.String())
	}
	return out
}
