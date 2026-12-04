package main

import "testing"

func TestParseFlags(t *testing.T) {
	tests := []struct {
		name  string
		args  []string
		want  flags
		fails bool
	}{
		{name: "no arguments", args: nil},
		{
			name: "url argument",
			args: []string{"https://github.com/o/r/pull/1"},
			want: flags{input: "https://github.com/o/r/pull/1"},
		},
		{
			name: "flags before the argument",
			args: []string{"--engine", "claude", "--dry-run", "o/r#2"},
			want: flags{engine: "claude", dryRun: true, input: "o/r#2"},
		},
		{
			name: "flags after the argument",
			args: []string{"o/r#2", "--home", "/tmp/docket"},
			want: flags{home: "/tmp/docket", input: "o/r#2"},
		},
		{name: "unknown flag", args: []string{"--nope"}, fails: true},
		{name: "flag with no value", args: []string{"--engine"}, fails: true},
		{name: "two pull requests", args: []string{"1", "2"}, fails: true},
		{name: "mcp", args: []string{"mcp"}, want: flags{mcp: true}},
		{
			name: "mcp with flags",
			args: []string{"--home", "/tmp/docket", "mcp", "--engine", "claude"},
			want: flags{home: "/tmp/docket", engine: "claude", mcp: true},
		},
		{name: "mcp with a pull request", args: []string{"mcp", "o/r#2"}, fails: true},
		{name: "mcp in a dry run", args: []string{"--dry-run", "mcp"}, fails: true},
		{name: "account", args: []string{"account"}, want: flags{account: true}},
		{name: "account use", args: []string{"account", "use", "~/.claude-work"}, want: flags{account: true, accountUse: "~/.claude-work"}},
		{name: "account use default", args: []string{"account", "use", "default"}, want: flags{account: true, accountUse: "default"}},
		{name: "account use an email", args: []string{"account", "use", "me@home.example"}, want: flags{account: true, accountUse: "me@home.example"}},
		{
			name: "account with a home",
			args: []string{"--home", "/tmp/docket", "account"},
			want: flags{home: "/tmp/docket", account: true},
		},
		{
			name: "account use in a dry run",
			args: []string{"--dry-run", "account", "use", "/opt/claude-max"},
			want: flags{dryRun: true, account: true, accountUse: "/opt/claude-max"},
		},
		{
			name: "account use with the dry run after it",
			args: []string{"account", "use", "/opt/claude-max", "--dry-run"},
			want: flags{dryRun: true, account: true, accountUse: "/opt/claude-max"},
		},
		{name: "account use with no account", args: []string{"account", "use"}, fails: true},
		{name: "account use with an empty account", args: []string{"account", "use", ""}, fails: true},
		{name: "account use with two accounts", args: []string{"account", "use", "a", "b"}, fails: true},
		{name: "account with an unknown verb", args: []string{"account", "foo"}, fails: true},
		{name: "account with a pull request", args: []string{"account", "o/r#2"}, fails: true},
		{name: "account with an engine before it", args: []string{"--engine", "claude", "account"}, fails: true},
		{name: "account with an engine after it", args: []string{"account", "--engine", "claude"}, fails: true},
		{name: "account use with an engine", args: []string{"account", "use", "default", "--engine", "codex"}, fails: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseFlags(tc.args)
			if tc.fails {
				if err == nil {
					t.Fatalf("parseFlags(%v) succeeded, want an error", tc.args)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseFlags(%v): %v", tc.args, err)
			}
			if got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
