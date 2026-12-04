package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/haacked/docket/internal/core/account"
	"github.com/haacked/docket/internal/core/config"
	"github.com/haacked/docket/internal/core/session"
)

// runAccount runs docket account: it reports the rotation, or with
// opts.accountUse set, makes that account the default and then reports the
// rotation. A dry run reports what it would write and writes nothing.
func runAccount(ctx context.Context, w io.Writer, opts flags, svc *session.Service) error {
	if opts.accountUse != "" {
		use := svc.UseAccount
		if opts.dryRun {
			use = svc.ExplainUseAccount
		}
		result, err := use(ctx, opts.accountUse)
		if err != nil {
			return err
		}
		fmt.Fprint(w, formatUse(result, svc.Paths.Config, opts.dryRun))
		if opts.dryRun {
			return nil
		}
		fmt.Fprintln(w)
	}
	rot, err := svc.Rotation(ctx)
	if err != nil {
		return err
	}
	fmt.Fprint(w, formatRotation(rot))
	return nil
}

func formatUse(use session.AccountUse, path string, dryRun bool) string {
	name := account.Name(use.Target.Dir)
	if use.Target.Dir == "" {
		name += " (claude's own login)"
	}
	if use.Unchanged {
		return name + " is already the default account.\n"
	}
	var b strings.Builder
	switch {
	case dryRun:
		fmt.Fprintf(&b, "docket would make %s the default account by writing to %s:\n", name, path)
	default:
		fmt.Fprintf(&b, "%s is now the default account.\n", name)
	}
	switch {
	case use.Added && dryRun:
		b.WriteString("It is not in the rotation, so it would join it at the front.\n")
	case use.Added:
		b.WriteString("It was not in the rotation, so it now heads it.\n")
	}
	switch {
	case use.Pinned && dryRun:
		b.WriteString("config.toml would name the default from then on, so CLAUDE_CONFIG_DIR would no longer pick it.\n")
	case use.Pinned:
		b.WriteString("config.toml names the default from now on, so CLAUDE_CONFIG_DIR no longer picks it.\n")
	}
	if dryRun {
		fmt.Fprintf(&b, "  %s = %q\n", config.KeyClaudeConfigDir, use.Head)
		if len(use.Fallbacks) > 0 {
			fmt.Fprintf(&b, "  %s = [%s]\n", config.KeyClaudeFallbackConfigDirs, quoted(use.Fallbacks))
		}
	}
	return b.String()
}

func quoted(values []string) string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		out = append(out, fmt.Sprintf("%q", v))
	}
	return strings.Join(out, ", ")
}

func formatRotation(rot session.Rotation) string {
	var b strings.Builder
	head := rot.Accounts[0]
	fmt.Fprintf(&b, "default: %s, %s\n", describe(head), headSource(rot.Source))
	next := fmt.Sprintf("next review: %s", describe(statusOf(rot, rot.Next.Account)))
	if rot.Next.Limited() {
		next += fmt.Sprintf(", though every account is over its usage limit; it resets first, at %s", account.When(rot.Next.Until))
	}
	fmt.Fprintln(&b, next)
	fmt.Fprintln(&b, "rotation:")
	var rows strings.Builder
	tw := tabwriter.NewWriter(&rows, 0, 0, 2, ' ', 0)
	for i, a := range rot.Accounts {
		limit := ""
		if !a.Until.IsZero() {
			limit = "over its usage limit until " + account.When(a.Until)
		}
		fmt.Fprintf(tw, "  %d. %s\t%s\t%s\n", i+1, account.Name(a.Dir), a.Label, limit)
	}
	tw.Flush()
	for line := range strings.Lines(rows.String()) {
		b.WriteString(strings.TrimRight(line, " \n") + "\n")
	}
	return b.String()
}

func statusOf(rot session.Rotation, dir string) session.AccountStatus {
	for _, a := range rot.Accounts {
		if a.Dir == dir {
			return a
		}
	}
	return session.AccountStatus{Dir: dir}
}

func describe(a session.AccountStatus) string {
	if a.Label == "" {
		return account.Name(a.Dir)
	}
	return fmt.Sprintf("%s (%s)", account.Name(a.Dir), a.Label)
}

func headSource(source config.HeadSource) string {
	switch source {
	case config.HeadEnvironment:
		return "from CLAUDE_CONFIG_DIR, because config.toml sets no claude_config_dir"
	case config.HeadClaudeDefault:
		return "claude's own login, because neither config.toml nor CLAUDE_CONFIG_DIR names an account"
	}
	return "from config.toml"
}
