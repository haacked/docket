# docket

docket is a terminal app for reviewing pull requests. You paste a PR URL, and docket starts a `claude` or `codex` session that runs the [review-code](https://github.com/haacked/review-code) skill against that PR. Once you submit the review, docket archives the record and deletes whatever it created.

**Status: early.** Starting a review in `claude` or `codex`, running it in the background under `claude`, reading what the session left on GitHub, submitting the review, reading and asking about the notes, reviewing a pull request again, starting reviews from the pull requests that request yours, cleaning up after a submitted review, and starting, following, and submitting reviews from an agent session are in place.

## The workflow it replaces

A review takes five manual steps today. Create a worktree for a scratch repository, run `/review-code <url> --draft` in it, read and discuss the review in the session, submit the review, then remember to delete the worktree. With docket you paste the URL, have the discussion, and submit. The discussion still happens in a real `claude` or `codex` session, because that is where a review gets useful.

## How it works

docket keeps one record per PR and moves it through `preparing`, `reviewing`, `drafted`, `submitted`, and `archived`. A review session that ends without posting anything new leaves the record `unreviewed`, which the dashboard lists under "No review posted". A background review that `claude` refused to start is `not_started`, listed under "Did not start". A record you added only to ask about an existing review starts as `drafted` when your draft is still pending and as `reviewed` when it is not. Apart from `x`, which stops the session, cleans up, and leaves the record `abandoned`, every transition comes from something docket observed, either a GitHub API response or a child process exit, never from what you said you would do. After the session exits, docket asks GitHub whether you have a review on that PR and whether it is still pending, then sets the state from the answer.

docket also asks whether the PR is still open. A record whose PR merged or closed is archived, unless you still have a pending review there: GitHub accepts a review on a merged PR, so that row stays, tagged `merged`, for you to submit or abandon. docket refuses to start a review on a PR that has already merged or closed. A record is only archived when docket reads GitHub for it: after a session exits, when a background review finishes, or when you press `r` or `R`.

Where docket launches the session depends on whether `review-code` already knows the repository, which it reads from `repos.conf`.

- **Repository listed in `repos.conf`.** docket makes no clone. It launches the session from its own scratch directory, so `review-code` takes its cross-repo path and provisions and tears down a worktree off your local clone, exactly as it does today.
- **Repository not listed.** docket makes a shallow clone of the PR head under `~/.docket/clones/<org>/<repo>/pr-<N>` and launches the session there, so `review-code` reads whole files instead of falling back to a diff-only review. docket deletes the clone once the review is submitted.

## Background reviews

A review runs in the background by default, so you can start several and keep working. `ctrl+b` on the new review screen runs it in this terminal instead, and `default_run = "terminal"` in `config.toml` makes the terminal the default:

```toml
default_run = "terminal"   # or "background", the default
```

docket asks `claude` every fifteen seconds how each session is doing. The line under each running row shows claude's one-line summary of what the session is doing and how many agents it is running. When a session is waiting for you, because it asked a question or stopped to ask permission to run a tool, its row moves to a Waiting for you group at the top of the dashboard, the line turns red and says what the session needs, and `enter` opens the session so you can answer it. When claude has not updated its summary for ten minutes, the line says how long the session has been quiet, which is your cue to open it and look. When a session finishes, docket reads GitHub for what it left and moves the record on, the same way it does after a session you sat through. review-code ends a background review once it has posted the draft, often by asking whether to submit it, and the session then waits on you rather than finishing. When your draft is on GitHub, docket moves that row to Drafted anyway, so `s` submits it from the dashboard, and `enter` still opens the session if you would rather answer it there. If you open a drafted row's session and leave it working, docket cannot tell whether the session is changing the review, so the row goes back to Reviewing until the session ends its turn. `s` still submits the draft meanwhile, and submitting leaves a session that is still working running.

Starting a review tells docket you trust the pull request, so docket marks the directory the review runs in as trusted in the `.claude.json` of the account the review runs under. That is the scratch directory for a tier-1 review and the review's own clone for a tier-2 one. `claude` then neither asks whether to trust the folder nor refuses a background review there. docket marks no other directory, so your own checkouts, and the worktrees review-code makes from them, keep their own answers. Each clone stays trusted after docket deletes it, as every folder you have trusted does. A plain `claude` you start in a clone runs the hooks in the pull request's `.claude/` settings and can start the MCP servers in its `.mcp.json`. docket's own sessions run neither, because they load only your user settings.

When docket cannot write that file, `claude` runs a background session only in a directory you have trusted, and it can ask that question only in a terminal. When it refuses a review for that reason, docket hands the terminal to `claude` in that directory. Pick "Yes, I trust this folder", and docket starts the review again. Tier-1 reviews share one directory, so this happens once for all of them. Each tier-2 review clones into a directory of its own, so it happens once for each. A review that still does not start waits under "Did not start" with claude's reason, and `enter` starts it again.

`enter` puts a background session back on your terminal. While `claude` is still holding the session that means `claude attach`, and once the session is stopped it means `claude --resume`; docket picks the one that works. Leaving a session that is still working does not end the review, it goes back to running and docket keeps watching it.

A background session outlives the docket that started it, so quitting docket does not stop the review and starting docket again picks it back up. `x` stops the session before deleting anything, and it never runs `claude rm`, so the conversation survives.

Reviewing your own pull request works. review-code leaves the draft review out of one unless it is asked, so docket asks when the author is you.

Only `claude` runs background reviews. `codex` 0.150.1 has no background mode, so a `codex` review runs in this terminal whatever the default says, and the new review screen says so.

## Effort

docket can pass `claude` an `--effort` level, set by the kind of session in an `[effort]` table in `config.toml`:

```toml
[effort]
review = "xhigh"   # reviews of someone else's pull request
own_pr = "high"    # reviews of your own pull request; review's level when unset
ask = "medium"     # sessions that answer questions about a review's notes
```

Each level is one of `low`, `medium`, `high`, `xhigh`, or `max`. When `review` or `ask` is unset or empty, docket passes no flag, so `claude` uses your own settings. An unset or empty `own_pr` takes `review`'s level. `ask` does not fall back to `review`. docket refuses a `config.toml` with any other level or any other key in `[effort]`, so keep top-level keys above the table. `ctrl+e` on the new review screen overrides the level for that one review: it cycles from "by config" through `low` to `max` and back. A re-review started with `u` takes its level from `config.toml`. The review session's level is stored with the review, so opening that session again later runs at the same level. A question session takes the `ask` level that `config.toml` has when the session opens. Only `claude` takes a level for now. review-code under `codex` runs each reviewer as its own `codex` process at the reasoning effort in that reviewer's own config, so docket passes `codex` nothing.

## Claude account

docket runs `claude` under the account that `CLAUDE_CONFIG_DIR` names in the shell you start it from, or under claude's default login when that is unset. To review under another account, sign that account in to a config directory of its own (run `CLAUDE_CONFIG_DIR=~/.claude-work claude` and then `/login`), and link `review-code` into that directory's `skills` folder, because a new config directory has none of your skills. Then name the directory in `config.toml`:

```toml
claude_config_dir = "~/.claude-work"
```

Each review keeps the account it started under, so a change to this setting applies only to new reviews. docket still resumes, attaches to, and stops the open ones under their own account. Each account keeps its own list of trusted directories, and docket marks the directory in the list of whichever account a review runs under.

To keep reviewing when an account runs out of usage, list the accounts to fall back to, in the order to try them. `~/.claude` names claude's default login:

```toml
claude_config_dir = "~/.claude-work"
claude_fallback_config_dirs = ["~/.claude"]
```

When claude refuses a background review because its account is over a usage limit, or cuts one short because the account reached its limit partway through, and the session has posted nothing, docket stops that session and starts the review again under the first account in the list that is not over a limit. Each new review runs under the first account in the list that is not over a limit, so docket goes back to an earlier account as soon as its limit resets. When every account is over its limit, the review waits under "Did not start" with the time the first limit resets, and `enter` starts it again. A review you run in this terminal shows you claude's refusal itself. docket records the limit when the session ends, so `u` and the next review move to another account. docket keeps the limits claude reported in `~/.docket/limits.jsonl`. claude counts usage per login, so a limit on one directory also holds every other directory signed in to the same login, and docket skips them all. Listing two directories signed in to one login therefore adds nothing to fall back to. A limit can lift before the time claude gave. Before docket skips an account for a limit it recorded, it reads the account's usage, and it uses the account when every limit there is under 100%. It reads each account at most once every five minutes, and it trusts the recorded limit when the reading fails. A session that claude answers on an account also clears that account's recorded limits.

The dashboard's title line names the account the next review runs under, or says until when every account is over its limit. Each claude row ends with the account its session runs under. docket names an account by the email and plan it is signed in as, such as `me@example.com Max`, and by its config dir when it cannot read them.

### Switching the default account

`docket account` shows the rotation: the default account (the first one docket tries) and what names it, the account the next review runs under, and each account in order with the time its usage limit resets when one is in force:

```
$ docket account
default: ~/.claude-work (me@work.example Team), from config.toml
next review: ~/.claude-max (me@home.example Max)
rotation:
  1. ~/.claude-work  me@work.example Team  over its usage limit until Dec 9 2:00 AM
  2. ~/.claude-max   me@home.example Max
```

`docket account use <account>` makes an account the default. Name it as `default` for claude's default login, as a config dir that starts with `/` or `~`, or as the email it is signed in as. docket moves that account to the front and keeps the others in their order behind it, so no account leaves the rotation, and it rewrites `claude_config_dir` and `claude_fallback_config_dirs` in `config.toml` in one write. The rewrite drops the comments in `config.toml`, as the teams screen's save does. A config dir that is not in the rotation joins it at the front, but only once claude has a login there under that exact spelling. claude looks up its credentials by the exact string, so `/x/` has no login even when `/x` does. An email that two accounts in the rotation share is refused, so name the config dir instead. `--dry-run` prints the keys it would write and writes nothing.

The default is where the rotation starts, not an override of it. While the default is over a usage limit, new reviews still run under the next account that has usage left, and they go back to the default as soon as its limit resets or its usage reading shows room. `docket account` shows both, so you can see when the next review will run somewhere else and until when. Open reviews keep the account they started under. A running dashboard or `docket mcp` picks up the new default on its next read of `config.toml`, within a couple of seconds for the dashboard and at the next tool call for the server.

When `config.toml` sets no `claude_config_dir`, the default is the `CLAUDE_CONFIG_DIR` of the shell you run `docket account use` from, or claude's default login when that is unset. `use` keeps that account in the rotation behind the new default and writes `claude_config_dir`, so from then on `config.toml` names the default and `CLAUDE_CONFIG_DIR` no longer does. A claude session exports the variable of its own account, so a shell inside one can name a different default than the shell that started the dashboard. `use` keeps the account its own shell names, and the dashboard's own default then leaves the dashboard's rotation unless `claude_fallback_config_dirs` already lists it. To keep it, run `use` from the shell that started the dashboard, or set `claude_config_dir` first. `use` refuses to run while `CLAUDE_CONFIG_DIR` names claude's own directory, such as `~/.claude`, and `config.toml` names no default, because claude reads that value as a login of its own and `config.toml` cannot tell it apart from the default login.

## Review requests

`i` on the dashboard lists the open pull requests waiting on your review, from the requests that name you and from each team you choose, in four sections. Yours holds the requests that name you, the team requests you are assigned to, and any pull request docket already has an open record for. Needs a reviewer holds the team requests that no member of the team has taken, with your teammates' pull requests first. Covered by a teammate holds the ones a member of the team has taken, and its rows stay hidden until `c`. New commits, not re-requested holds the team requests you already reviewed whose head moved since and that nobody asked you to review again, drawn faint, and each of its rows says how long ago you reviewed, so a row that sits there a while is a prompt to ask the author whether it is ready. Such a row stays in that section even when you are assigned to it or docket has an open record for it. `t` on that screen lists the teams GitHub says you belong to: `space` checks a team, `enter` saves the checked ones and searches again, and `esc` goes back without saving. Listing your teams needs the `read:org` scope, which `gh auth refresh -s read:org` grants. The choice is saved to `config.toml`, which you can also edit by hand, for instance to add a team you do not belong to:

```toml
teams = ["PostHog/team-feature-flags"]
```

Saving from the teams screen changes only `teams` and keeps your other settings as the file has them, but comments in the file do not survive. The author of a pull request is usually assigned to it, so docket counts only another assignee as its reviewer. A teammate is a member of the team whose request listed the pull request, which docket reads from GitHub with the same `read:org` scope. A pull request whose only reviewer is outside the team still needs a reviewer, and its row names that person. No person answers for a bot's pull request, so a teammate assigned to it is its reviewer. The exception is a pull request whose body says PostHog's bot started it for a person (`Task started by: a person`). The bot assigns that person when it opens the pull request, so docket reads the pull request's events for that first assignment, counts the person as its author, and names them on the row as `posthog[bot] for <login>`. When that read fails, the row stays under Needs a reviewer and the error shows above the list. With more than one team, each team's row names its team. Draft pull requests are hidden, and each section's heading says how many of its own it hides. `d` shows them, drawn faint, and `d` again hides them. A draft that shows can be marked and reviewed like any other row, and hiding the drafts drops their marks. A pull request that asks for both you and a team appears only under you. A team's requests leave out the pull requests you opened, and the bot's pull requests that you started. It also leaves out one you have reviewed at its current commit, even when the team is asked again. When commits have landed since your review and your latest review was a comment or a request for changes, it shows under New commits, not re-requested. It leaves that section only once someone other than you asks you or one of your teams to review it after that review. Further pushes do not take it out of the section, and neither does docket's handoff, which asks your team again as you, or a request that was later removed. A draft in that state shows there while `d` shows drafts. A reply in a review thread does not count as a review. When the author asks you again by name, the pull request shows in your own section. `space` marks rows, and `enter` starts every marked pull request as a background review, one after another, under the default engine when it has a background mode and under `claude` otherwise. When you are not assigned to some of the marked pull requests, `enter` first asks whether to assign you on GitHub: `y` assigns you to each one once its review starts, so your teammates' lists show it as taken, `n` starts the reviews without assigning you, and `esc` goes back to the list with your marks kept. Before starting any of them, docket checks each marked pull request for review notes or a review of yours on GitHub, which is what a pull request whose author asked you to review it again has. When it finds any, it lists them and asks once for all of them: `a` appends, which reviews what changed since your last review, `o` overwrites with a review of the whole pull request, `s` starts only the others, and `esc` goes back to the list with your marks kept. With nothing marked, `enter` opens the new review screen with the selected pull request filled in, so a single review can still run in this terminal or under `codex`. `o` opens the selected pull request on GitHub, so you can read it before you decide to review it. When docket already has an open record for a pull request, its row shows that record's state and cannot be marked, and `enter` on it opens that review, the same as on the dashboard. A team whose search fails shows GitHub's error above the list, and the rest of the list still shows.

`p` shows the other pull requests that changed since your review and did not ask you again, the ones no team search lists, because authors often push fixes and forget to request your review. A pull request shows there when it is open and not a draft, your latest review was a comment or a request for changes rather than an approval, it does not ask for your review or asks only through a team request made before your review or by you, and its head is a commit none of your reviews was made on. A reply in a review thread and a pending draft do not count as reviews. The rows come in two sections: outside contributors, and members of the pull request's organization, which is where a bot's pull request goes too. Each row says how many commits landed after the commit you reviewed, how many force pushes GitHub recorded after your review, and how long ago you reviewed. GitHub records no time for an ordinary push, and a rebase rewrites the dates on the commits, so docket counts commits rather than pushes. Finding these costs a few reads for each pull request you reviewed, so docket searches for them only once you press `p`, and while the screen shows them `r` searches for them again. The first read that fails ends the search, and its error shows above the list.

The list is a GitHub search, which allows 30 requests a minute, so docket searches when the screen opens and when you press `r`, and never on a timer.

Review notes stay where `review-code` writes them, at `~/.agents/skills/review-code/.reviews/<org>/<repo>/pr-<N>.md`. docket records the path, and never moves or deletes the file.

docket drives the `claude` and `codex` CLIs under your existing subscription. It never uses an Anthropic or OpenAI API key. To check whether a claude account has usage left, it reads the account's usage the way claude's `/usage` does, with the login claude already keeps.

Every `claude` session docket starts loads only your user settings (`--setting-sources user`). A pull request's own `.claude/settings.json` could define hooks that run commands on your machine, and its author controls that file, so docket leaves it out. Your own hooks, skills, and permissions still apply. Those sessions also run with Remote Control off (`--settings '{"remoteControlAtStartup":false}'`), even when your settings turn it on for every session.

## From an agent session

`docket mcp` serves docket over the [Model Context Protocol](https://modelcontextprotocol.io) on stdin and stdout, so an agent session can start reviews, see where they stand, and submit them. Register it with `claude` from the directory whose sessions should have it:

```
claude mcp add docket -- docket mcp
```

`claude mcp add -s user docket -- docket mcp` registers it for every directory instead. The background review sessions docket starts get none of its tools either way, because they read what the pull request's author wrote and nobody is there to confirm a tool call. docket denies `mcp__docket` when it launches them, so keep the name `docket` when you register the server. The server's instructions tell an agent to confirm the event and the body with you before it submits.

It offers three tools:

- `start_review` starts a background review of a pull request, as the new review screen does. When the pull request already has review notes or a review of yours, it starts nothing and says what it found. The agent then asks you whether to append or overwrite and calls it again with your answer.
- `list_reviews` lists your open reviews and what each running session is doing. It asks `claude` about the running sessions and reads GitHub for the ones that finished, as the dashboard does every fifteen seconds, so a review whose draft is posted reads `drafted` even when no dashboard is open.
- `submit_review` submits a drafted review as `COMMENT`, `APPROVE`, or `REQUEST_CHANGES` and archives it. Leave the body out to keep the summary review-code posted with the draft. A review that blocks the pull request is handed back to your team, as it is from the submit screen, and the result's `handoff` says what docket did.

Every review the server starts runs in the background under `claude`, because the server has no terminal to give a session, and `codex` has no background mode. docket marks the review's directory as trusted before it starts the session, so `claude` refuses one for trust only when docket could not write its config. Then `start_review` names the directory and the command to run there, such as `env -u CLAUDE_CONFIG_DIR claude --setting-sources user --settings '{"remoteControlAtStartup":false}' /exit` for your default account. For another account it sets `CLAUDE_CONFIG_DIR` to that account's directory instead, because `claude` records trust in each account's own config. Run it there once, accept the prompt, and have the agent call `start_review` again. A plain `claude` would load the pull request's own `.claude/settings.json` and run its hooks. Or press `enter` on the row in docket, which asks the same question and then starts the review. A pull request that docket clones gets a directory of its own, so this can happen once for each of them. A session that stops to ask you something shows as waiting in `list_reviews`, and `enter` on its row in docket opens it so you can answer.

The server and the dashboard share the index, so a review started from an agent session shows up in a running docket, and the other way round. Abandoning a review, asking about the notes, and reviewing again are only on the dashboard. `start_review` refuses a pull request docket already has open, and when that review failed to set up or cannot start, the refusal tells the agent to have you abandon it with `x`. When an agent working in a review's clone submits that review, docket keeps the clone. The archive finishes when that session ends, if docket opened it, or when you press `r` on the row once the session is done. `R` leaves that row alone. `--dry-run` does not apply to `docket mcp`.

## Requirements

- Go 1.26, to build
- git
- `gh`, authenticated
- `claude`
- [review-code](https://github.com/haacked/review-code), installed

At startup docket checks that `git`, `gh`, and the engine's binary are on your PATH, so a missing tool fails before you start a review rather than inside one. It makes no network call until it needs one, and an authentication problem surfaces as the agent's own output.

## Commands

```
docket                                        open the dashboard
docket https://github.com/org/repo/pull/123   open the dashboard with that PR ready to review
docket --dry-run o/r#123                      say what would happen, start and record nothing
docket mcp                                    serve reviews to an agent session over MCP
docket account                                show the claude accounts and the default
docket account use ~/.claude-work             make an account the default
```

A pull request can be a URL, `org/repo#123`, or a bare number once `default_repo` is set in `config.toml`.

Dashboard keys: `n` new review, `i` review requests, `enter` open the review session, or a session to ask about the notes when the record has no review session, `s` submit your pending review, `v` view the notes, `o` open the pull request on GitHub, `u` review again by appending to or overwriting the review, `x` abandon, `r` refresh the selected record from GitHub, `R` refresh every record, `a` show archived records, `?` show the full key reference, `q` quit.

On the new review screen, `tab` picks the engine, `ctrl+b` chooses between this terminal and the background, and `ctrl+e` overrides the effort (see [Effort](#effort)). With the default settings, `enter` starts a `claude` review in the background and leaves you on the dashboard. When the pull request already has review notes or a review of yours on GitHub, the screen asks what to do with it: `v` opens it: docket adds it to the dashboard without reviewing again and opens a session to ask questions about the notes, and `enter` on that row opens the session again later (if you have that session post a draft or submit the review, docket reads it from GitHub when the session ends), `a` re-reviews and appends to the notes, and `o` re-reviews from scratch. docket passes your answer to review-code as `--append` or `--overwrite`, so review-code never stops to ask, in the terminal or in the background. On the submit screen, no event starts chosen: `tab` picks one, and `ctrl+s` refuses to submit until you do. The body starts with the summary review-code posted with the draft, so you can edit it before submitting. A body you leave untouched or empty keeps that summary as it is on GitHub. Approving is not offered on your own pull request, because GitHub refuses it. On the notes screen, `e` opens the file in `$EDITOR`. `o` on the dashboard, the notes screen, or the review requests screen opens the pull request in your browser. When your review is still a draft, the page opens on the Conversation tab at that draft, which GitHub shows there to you alone. It runs `$BROWSER` when that is set, and otherwise `open` on macOS or `xdg-open` elsewhere. docket does not give `$BROWSER` the terminal, so it must name a graphical browser. The notes follow your terminal's background, and `GLAMOUR_STYLE` overrides that with any glamour style name, such as `light`, `dracula`, or `notty`. `?` opens the full key reference from the dashboard or the notes screen; `esc` or `?` closes it again. New review and submit leave `?` out of their own hints, because each holds a free-text field where a `?` is something you might actually want to type.

When a review you submit blocks the pull request, docket hands it back to your team, so that a teammate can finish the review if you are away when the author fixes it. A review blocks when you submit it as `REQUEST_CHANGES`, or as `COMMENT` with an inline comment that starts with review-code's `` `blocking` `` prefix. docket asks each team in `teams` that was ever asked to review the pull request to review it again, and when you are among the pull request's assignees, where `y` on the review requests screen puts you, it removes you. GitHub already takes you off the requested reviewers when you submit. When none of your teams was asked to review the pull request, docket asks no team and says so. An approval, a comment with no blocking finding, and a review of your own pull request hand nothing back. When a step of the handoff fails, the review still counts as submitted, and the status line says what failed.

State lives in `~/.docket`, which `DOCKET_HOME` or `--home` overrides. It holds an append-only `index.jsonl`, `clones/` for shallow clones, `scratch/` for the tier-1 launch directory, and `config.toml`. Two docket instances can run at once: every write appends one line while holding a lock, and nothing is rewritten in place. Each instance also polls the index file every couple of seconds, so a review started in one shows up on the other's dashboard shortly after. docket also reads `config.toml` again within a couple of seconds of an edit, so a change to the accounts, the teams, `github_user`, `default_repo`, or the `[effort]` table applies without a restart. The other keys apply when docket next starts. docket ignores the file while it is empty or missing and keeps the settings it read last.

## Build

The scripts in `bin/` follow PostHog's [scripts convention](https://posthog.com/handbook/engineering/conventions/scripts).

```
bin/setup     download the Go modules; run it once after cloning
bin/build     build ./docket
bin/start     run docket from source; arguments pass through, as in bin/start --dry-run o/r#123
bin/test      check formatting, run go vet, and run the tests; flags pass through to go test
bin/fmt       format the Go code, and the scripts in bin/ when shfmt is installed
bin/update    download the modules go.mod names, after a pull
bin/install   build docket and install it on your PATH; run it again after a pull
```

To put docket on your PATH, run `bin/install` from the clone, or `go install github.com/haacked/docket/cmd/docket@latest`.

## License

MIT. See [LICENSE.md](LICENSE.md).
