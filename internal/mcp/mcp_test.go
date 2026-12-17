package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/haacked/docket/internal/core/clone"
	"github.com/haacked/docket/internal/core/config"
	"github.com/haacked/docket/internal/core/exec"
	"github.com/haacked/docket/internal/core/gh"
	"github.com/haacked/docket/internal/core/git"
	"github.com/haacked/docket/internal/core/index"
	"github.com/haacked/docket/internal/core/pr"
	"github.com/haacked/docket/internal/core/requests"
	"github.com/haacked/docket/internal/core/review"
	"github.com/haacked/docket/internal/core/session"
)

const (
	me       = "haacked"
	pull     = "haacked/docket#7"
	bgID     = "0a1b2c3d"
	launched = "backgrounded · " + bgID + "\n"
)

// fakeGitHub answers for one pull request. A submit turns the pending review
// into a submitted one, which is what detection reads back afterwards.
type fakeGitHub struct {
	reviews    []review.GHReview
	reviewsErr error
	prState    review.PRState
	submits    []string
	// requestedTeams names the teams RequestEvents reports as requested, by
	// slug. handoffs records each team request
	// and unassign as "teams <teams>" and "unassign <login>".
	requestedTeams []string
	handoffs       []string
}

func (f *fakeGitHub) Login(context.Context) (string, error) { return me, nil }

func (f *fakeGitHub) PR(context.Context, pr.Ref) (gh.PRInfo, error) {
	info := gh.PRInfo{Number: 7, Title: "Add a thing", HeadRefName: "haacked/a-thing", State: cmp.Or(f.prState, review.PROpen)}
	info.Author.Login = "someone"
	return info, nil
}

func (f *fakeGitHub) Reviews(context.Context, pr.Ref) ([]review.GHReview, error) {
	return f.reviews, f.reviewsErr
}

func (f *fakeGitHub) SubmitReview(_ context.Context, _ pr.Ref, id int64, event, body string) error {
	f.submits = append(f.submits, fmt.Sprintf("%d %s %q", id, event, body))
	for i := range f.reviews {
		if f.reviews[i].ID == id {
			now := time.Now()
			f.reviews[i].State = "COMMENTED"
			f.reviews[i].SubmittedAt = &now
		}
	}
	return nil
}

func (f *fakeGitHub) ReviewRequests(context.Context, string) ([]requests.PR, error) { return nil, nil }

func (f *fakeGitHub) Timeline(context.Context, pr.Ref) (requests.Timeline, error) {
	return requests.Timeline{}, nil
}

func (f *fakeGitHub) Teams(context.Context) ([]string, error) { return nil, nil }

func (f *fakeGitHub) TeamMembers(context.Context, string) ([]string, error) { return nil, nil }

func (f *fakeGitHub) FirstAssignee(context.Context, pr.Ref, string) (string, error) { return "", nil }

func (f *fakeGitHub) Assign(context.Context, pr.Ref, string) error { return nil }

func (f *fakeGitHub) Unassign(_ context.Context, _ pr.Ref, login string) (bool, error) {
	f.handoffs = append(f.handoffs, "unassign "+login)
	return true, nil
}

func (f *fakeGitHub) ReviewComments(context.Context, pr.Ref, int64) ([]string, error) {
	return nil, nil
}

func (f *fakeGitHub) RequestEvents(_ context.Context, ref pr.Ref) ([]requests.RequestEvent, error) {
	var events []requests.RequestEvent
	for _, slug := range f.requestedTeams {
		events = append(events, requests.RequestEvent{Requester: "someone", Team: ref.Org + "/" + slug})
	}
	return events, nil
}

func (f *fakeGitHub) RequestTeamReview(_ context.Context, _ pr.Ref, teams []string) error {
	f.handoffs = append(f.handoffs, "teams "+strings.Join(teams, ","))
	return nil
}

func (f *fakeGitHub) post(r review.GHReview) {
	r.User.Login = me
	f.reviews = append(f.reviews, r)
}

type fixture struct {
	svc    *session.Service
	gh     *fakeGitHub
	runner *exec.Fake
	client *sdk.ClientSession
	// elapsed moves the service's clock forward by a minute for each tool call,
	// so a poll never runs inside the grace a launch gives its session.
	elapsed *atomic.Int64
}

// newFixture is a real service over a temporary index, connected to a client
// through the SDK's in-memory transport. The pull request is not in repos.conf,
// so every review is a tier-2 clone. claude reports an id for every start.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	paths, err := config.NewPaths(t.TempDir())
	if err != nil {
		t.Fatalf("config.NewPaths: %v", err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	runner := &exec.Fake{Results: map[string]exec.Result{
		"branch --show-current": {Stdout: "haacked/a-thing\n"},
		"ls-files":              {Stdout: "README.md\n"},
		"--bg":                  {Stdout: launched},
		"agents --json":         {Stdout: "[]"},
	}}
	gitc := git.New(runner)
	github := &fakeGitHub{}
	svc := &session.Service{
		Cfg: config.Config{
			ReviewCodeDir:    t.TempDir(),
			ClaudeDefaultDir: t.TempDir(),
			DefaultEngine:    "claude",
			GitHubUser:       me,
		},
		Paths:  paths,
		Store:  index.New(paths.Index, paths.Lock),
		GH:     github,
		Git:    gitc,
		Cloner: clone.New(gitc, paths),
		Runner: runner,
	}
	elapsed := &atomic.Int64{}
	svc.Now = func() time.Time { return time.Now().Add(time.Duration(elapsed.Load())) }

	serverEnd, clientEnd := sdk.NewInMemoryTransports()
	if _, err := New(svc, "claude").Connect(t.Context(), serverEnd, nil); err != nil {
		t.Fatalf("connect the server: %v", err)
	}
	client, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "v0"}, nil).Connect(t.Context(), clientEnd, nil)
	if err != nil {
		t.Fatalf("connect the client: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return &fixture{svc: svc, gh: github, runner: runner, client: client, elapsed: elapsed}
}

func (f *fixture) call(t *testing.T, name string, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	f.elapsed.Add(int64(time.Minute))
	res, err := f.client.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

// start calls start_review for the pull request with any further arguments.
// useAccount points config.toml at a claude account of its own, in a directory
// with the given name, and returns that directory.
func (f *fixture) useAccount(t *testing.T, name string) string {
	t.Helper()
	account := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(account, 0o755); err != nil {
		t.Fatal(err)
	}
	body, err := toml.Marshal(map[string]string{"github_user": me, config.KeyClaudeConfigDir: account})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.svc.Paths.Config, body, 0o644); err != nil {
		t.Fatal(err)
	}
	return account
}

func (f *fixture) start(t *testing.T, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	return f.call(t, "start_review", withPull(args))
}

// started starts the review and reports what start_review said.
func (f *fixture) started(t *testing.T) startOutput {
	t.Helper()
	return decode[startOutput](t, f.start(t, nil))
}

func (f *fixture) submit(t *testing.T, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	return f.call(t, "submit_review", withPull(args))
}

func (f *fixture) listed(t *testing.T) listOutput {
	t.Helper()
	return decode[listOutput](t, f.call(t, "list_reviews", nil))
}

// listedOne is the one review list_reviews reports.
func (f *fixture) listedOne(t *testing.T) Review {
	t.Helper()
	out := f.listed(t)
	if len(out.Reviews) != 1 {
		t.Fatalf("reviews = %+v, want one", out.Reviews)
	}
	return out.Reviews[0]
}

func withPull(args map[string]any) map[string]any {
	out := map[string]any{"pull_request": pull}
	for k, v := range args {
		out[k] = v
	}
	return out
}

// drafted starts a review whose session finished after posting review 55 as a
// pending draft. The index still reads reviewing until something polls.
func (f *fixture) drafted(t *testing.T) {
	t.Helper()
	f.started(t)
	f.gh.post(review.GHReview{ID: 55, State: review.StatePending})
	f.agents("done", "idle")
}

// reviewedBefore puts a review of mine that was submitted an hour ago on GitHub.
func (f *fixture) reviewedBefore() {
	earlier := time.Now().Add(-time.Hour)
	f.gh.post(review.GHReview{ID: 40, State: "COMMENTED", SubmittedAt: &earlier})
}

// agents sets what `claude agents --json --all` lists for the review's session.
func (f *fixture) agents(state, status string) {
	f.runner.Results["agents --json"] = exec.Result{Stdout: fmt.Sprintf(
		`[{"kind":"bg","id":%q,"sessionId":"5f0c2a9e-0000-4000-8000-000000000000","state":%q,"status":%q,"pid":42}]`,
		bgID, state, status,
	)}
}

// jobState writes claude's status file for the review's session.
func (f *fixture) jobState(t *testing.T, state string) {
	t.Helper()
	dir := filepath.Join(f.svc.Cfg.ClaudeJobsDir(""), bgID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) records(t *testing.T) []review.Record {
	t.Helper()
	records, err := f.svc.Records()
	if err != nil {
		t.Fatalf("Records: %v", err)
	}
	return records
}

// ran lists the commands the fixture ran that mention part.
func (f *fixture) ran(part string) []string {
	var out []string
	for _, line := range f.runner.Lines() {
		if strings.Contains(line, part) {
			out = append(out, line)
		}
	}
	return out
}

// launchFails makes claude refuse every background launch with stderr.
func (f *fixture) launchFails(stderr string) {
	f.runner.Results["--bg"] = exec.Result{Stderr: stderr, ExitCode: 1}
	f.runner.Errs = map[string]error{"--bg": errors.New("exit status 1")}
}

func decode[T any](t *testing.T, res *sdk.CallToolResult) T {
	t.Helper()
	if res.IsError {
		t.Fatalf("the tool failed: %s", text(res))
	}
	data, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("encode the structured content: %v", err)
	}
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	return out
}

// refused fails the test unless the tool failed with a message that mentions
// each of wants.
func refused(t *testing.T, res *sdk.CallToolResult, wants ...string) {
	t.Helper()
	if !res.IsError {
		t.Fatalf("the tool succeeded, want a failure: %s", text(res))
	}
	msg := text(res)
	for _, want := range wants {
		if !strings.Contains(msg, want) {
			t.Errorf("the refusal does not mention %q: %s", want, msg)
		}
	}
}

// omits fails the test when the tool's message mentions any of unwanted.
func omits(t *testing.T, res *sdk.CallToolResult, unwanted ...string) {
	t.Helper()
	msg := text(res)
	for _, u := range unwanted {
		if strings.Contains(msg, u) {
			t.Errorf("the message mentions %q: %s", u, msg)
		}
	}
}

func text(res *sdk.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func TestTheServerOffersItsThreeTools(t *testing.T) {
	f := newFixture(t)
	res, err := f.client.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if want := []string{"list_reviews", "start_review", "submit_review"}; !slices.Equal(names, want) {
		t.Errorf("tools = %v, want %v", names, want)
	}
}

// Every tool writes to the index. list_reviews archives a review it finds
// submitted, which stops the session and deletes the clone, and an append or an
// overwrite replaces the pending draft on GitHub. A client that trusts the hints
// must not read any of them as harmless.
func TestNoToolClaimsToBeReadOnlyOrHarmless(t *testing.T) {
	f := newFixture(t)
	res, err := f.client.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range res.Tools {
		a := tool.Annotations
		if a == nil {
			continue
		}
		if a.ReadOnlyHint {
			t.Errorf("%s claims to be read-only", tool.Name)
		}
		if a.DestructiveHint != nil && !*a.DestructiveHint {
			t.Errorf("%s claims to be harmless", tool.Name)
		}
	}
}

func TestStartReviewStartsABackgroundReview(t *testing.T) {
	f := newFixture(t)
	out := f.started(t)

	if out.Review.PullRequest != pull || out.Review.State != string(review.StateReviewing) {
		t.Errorf("review = %+v, want %s reviewing", out.Review, pull)
	}
	if out.Review.Mode != string(review.ModeBackground) {
		t.Errorf("mode = %q, want background", out.Review.Mode)
	}
	if out.Plan == "" {
		t.Error("the result does not say where the review runs")
	}
	if got := f.ran("--bg"); len(got) != 1 {
		t.Fatalf("launches = %v, want one claude --bg", got)
	}
	records := f.records(t)
	if len(records) != 1 || records[0].BGID != bgID {
		t.Errorf("records = %+v, want one carrying the background id", records)
	}
}

func TestStartReviewAsksWhatToDoWithAnExistingReview(t *testing.T) {
	f := newFixture(t)
	f.reviewedBefore()

	refused(t, f.start(t, nil), "submitted review", "append", "overwrite")

	if records := f.records(t); len(records) != 0 {
		t.Errorf("records = %+v, want none before the caller answers", records)
	}
	if got := f.ran("--bg"); len(got) != 0 {
		t.Errorf("launches = %v, want none", got)
	}
}

// Agents often send an empty string for an optional field they have no value
// for.
func TestStartReviewReadsAnEmptyAnswerAsNoAnswer(t *testing.T) {
	f := newFixture(t)
	f.reviewedBefore()

	refused(t, f.start(t, map[string]any{"existing": ""}), "already has a review", "submitted review")
}

func TestStartReviewAppendsWhenAsked(t *testing.T) {
	f := newFixture(t)
	f.reviewedBefore()

	decode[startOutput](t, f.start(t, map[string]any{"existing": "append"}))

	launches := f.ran("--bg")
	if len(launches) != 1 || !strings.Contains(launches[0], "--append") {
		t.Errorf("launches = %v, want one passing --append", launches)
	}
}

func TestStartReviewRejectsAnAnswerItDoesNotKnow(t *testing.T) {
	f := newFixture(t)
	refused(t, f.start(t, map[string]any{"existing": "ask"}))
	if records := f.records(t); len(records) != 0 {
		t.Errorf("records = %+v, want none", records)
	}
}

func TestStartReviewRefusesAPullRequestDocketAlreadyHasOpen(t *testing.T) {
	f := newFixture(t)
	f.started(t)

	refused(t, f.start(t, nil), "already", "reviewing", "list_reviews")

	if got := f.ran("--bg"); len(got) != 1 {
		t.Errorf("launches = %v, want only the first", got)
	}
}

// claude asks whether to trust a directory only on a terminal, which an MCP
// server does not have. The refusal has to tell the caller what to run. The
// next start has to start the record that the refusal left.
func TestStartReviewExplainsAnUntrustedDirectoryAndStartsItAgainAfterwards(t *testing.T) {
	f := newFixture(t)
	f.launchFails("Workspace not trusted. Run `claude` in /x once and accept the trust prompt, then retry.\n")

	res := f.start(t, nil)

	records := f.records(t)
	if len(records) != 1 || records[0].State != review.StateNotStarted {
		t.Fatalf("records = %+v, want one that did not start", records)
	}
	refused(t, res, records[0].Dir, "accept its trust prompt", "`env -u CLAUDE_CONFIG_DIR claude --setting-sources user --settings '{\"remoteControlAtStartup\":false}' /exit`", "enter on the review's row")
	omits(t, res, "press x")

	delete(f.runner.Errs, "--bg")
	f.runner.Results["--bg"] = exec.Result{Stdout: launched}
	out := f.started(t)

	if out.Review.State != string(review.StateReviewing) {
		t.Errorf("state = %q, want reviewing", out.Review.State)
	}
	records = f.records(t)
	if len(records) != 1 || records[0].BGID != bgID {
		t.Errorf("records = %+v, want the same record started", records)
	}
}

func TestStartReviewSaysHowToRetryALaunchClaudeRefusedForAnotherReason(t *testing.T) {
	f := newFixture(t)
	f.launchFails("Error: the background service is not running\n")

	res := f.start(t, nil)

	if records := f.records(t); len(records) != 1 || records[0].State != review.StateNotStarted {
		t.Fatalf("records = %+v, want one that did not start", records)
	}
	refused(t, res, "start_review tries it again", "press x")
	omits(t, res, "trust prompt")
}

// A pull request that merged while its row waited can never be reviewed. The
// refusal must not send the agent back to start_review.
func TestStartReviewTellsARefusedLaunchOfAMergedPullRequestOnlyToAbandonIt(t *testing.T) {
	f := newFixture(t)
	f.launchFails("Error: the background service is not running\n")
	f.start(t, nil)
	f.gh.prState = review.PRMerged

	res := f.start(t, nil)

	refused(t, res, "nothing left to review", "press x")
	omits(t, res, "start_review")
}

func TestStartReviewPointsADraftedReviewAtSubmitReview(t *testing.T) {
	f := newFixture(t)
	f.drafted(t)
	f.listedOne(t)

	res := f.start(t, nil)

	refused(t, res, "drafted", "submit_review")
	omits(t, res, "press x")
}

// Prepare records the review before it clones, so a failed clone leaves an open
// record that no tool can clear. The agent has to be told how to clear it
// rather than to wait for it.
func TestStartReviewSaysHowToClearAReviewThatFailedToSetUp(t *testing.T) {
	f := newFixture(t)
	f.runner.Errs = map[string]error{"fetch": errors.New("could not resolve host")}

	refused(t, f.start(t, nil), "could not resolve host", "press x")
	refused(t, f.start(t, nil), "preparing", "could not resolve host", "press x")
}

// A launch that exited zero may have started a session even though docket could
// not read its id. The record stays reviewing, and the poll looks for the
// session.
func TestStartReviewSaysASessionMayHaveStartedWhenItCannotReadTheID(t *testing.T) {
	f := newFixture(t)
	f.runner.Results["--bg"] = exec.Result{}

	refused(t, f.start(t, nil), "may have started", "list_reviews")
}

func TestListReviewsReportsAPollThatFailed(t *testing.T) {
	f := newFixture(t)
	f.started(t)
	f.runner.Errs = map[string]error{"agents --json": errors.New("claude is not responding")}

	out := f.listed(t)

	if len(out.Reviews) != 1 {
		t.Errorf("reviews = %+v, want the one still open", out.Reviews)
	}
	if !strings.Contains(out.PollError, "claude is not responding") {
		t.Errorf("poll_error = %q, want the agent's failure", out.PollError)
	}
}

// claude's own reading of the conversation can name a need while the session's
// reviewer agents still run. A working session therefore reports no need.
func TestListReviewsReportsWhatARunningSessionIsDoing(t *testing.T) {
	f := newFixture(t)
	f.started(t)
	f.agents("blocked", "busy")
	f.jobState(t, `{"detail":"running reviewers","tempo":"active","needs":"results from 2 reviewers","fan":[{},{},{"doneAt":1}]}`)

	got := f.listedOne(t)

	if got.State != string(review.StateReviewing) || got.Progress == nil {
		t.Fatalf("review = %+v, want reviewing with progress", got)
	}
	if p := *got.Progress; p.Detail != "running reviewers" || p.Agents != 2 || p.Waiting || p.Needs != "" {
		t.Errorf("progress = %+v, want running reviewers with 2 agents, neither waiting nor needing anything", p)
	}
}

func TestListReviewsSaysWhatAWaitingSessionNeeds(t *testing.T) {
	f := newFixture(t)
	f.started(t)
	f.agents("blocked", "idle")
	f.jobState(t, `{"tempo":"blocked","needs":"permission to run gh"}`)

	got := f.listedOne(t)

	if got.Progress == nil {
		t.Fatalf("review = %+v, want progress", got)
	}
	if p := *got.Progress; !p.Waiting || p.Needs != "permission to run gh" {
		t.Errorf("progress = %+v, want waiting on permission to run gh", p)
	}
}

// A permission prompt stops the session partway through its turn, and claude's
// listing reports it as waiting rather than idle.
func TestListReviewsSaysASessionAtAPermissionPromptIsWaiting(t *testing.T) {
	f := newFixture(t)
	f.started(t)
	f.agents("blocked", "waiting")
	f.jobState(t, `{"tempo":"blocked","needs":"approve Bash: gh pr diff 7"}`)

	got := f.listedOne(t)

	if got.State != string(review.StateReviewing) || got.Progress == nil {
		t.Fatalf("review = %+v, want reviewing with progress", got)
	}
	if p := *got.Progress; !p.Waiting || p.Needs != "approve Bash: gh pr diff 7" {
		t.Errorf("progress = %+v, want waiting on the permission prompt", p)
	}
}

// Nothing else moves a finished background session on while the TUI is closed.
// Listing therefore reads the agent and GitHub rather than the index alone.
func TestListReviewsMovesAFinishedSessionToDrafted(t *testing.T) {
	f := newFixture(t)
	f.drafted(t)

	got := f.listedOne(t)

	if got.State != string(review.StateDrafted) || !got.Submittable || got.ReviewID != 55 {
		t.Errorf("review = %+v, want drafted and submittable with review 55", got)
	}
	if got.Progress != nil {
		t.Errorf("progress = %+v, want none once the session finished", *got.Progress)
	}
}

func TestListReviewsLeavesOutClosedReviews(t *testing.T) {
	f := newFixture(t)
	f.started(t)
	if _, err := f.svc.Abandon(t.Context(), f.records(t)[0]); err != nil {
		t.Fatalf("Abandon: %v", err)
	}

	if out := f.listed(t); len(out.Reviews) != 0 {
		t.Errorf("reviews = %+v, want none", out.Reviews)
	}
}

func TestSubmitReviewSubmitsTheDraftListReviewsFound(t *testing.T) {
	f := newFixture(t)
	f.drafted(t)
	f.listedOne(t)

	out := decode[Review](t, f.submit(t, map[string]any{"event": review.EventComment}))

	if want := []string{`55 COMMENT ""`}; !slices.Equal(f.gh.submits, want) {
		t.Errorf("submits = %v, want %v", f.gh.submits, want)
	}
	if out.State != string(review.StateArchived) {
		t.Errorf("state = %q, want archived", out.State)
	}
}

// The draft can be on GitHub while the index still says reviewing, because only
// a poll moves the record on. Submitting must not need a list first.
func TestSubmitReviewSubmitsADraftTheIndexHasNotSeenYet(t *testing.T) {
	f := newFixture(t)
	f.drafted(t)

	out := decode[Review](t, f.submit(t, map[string]any{"event": review.EventComment}))

	if want := []string{`55 COMMENT ""`}; !slices.Equal(f.gh.submits, want) {
		t.Errorf("submits = %v, want %v", f.gh.submits, want)
	}
	if out.State != string(review.StateArchived) {
		t.Errorf("state = %q, want archived", out.State)
	}
}

func TestSubmitReviewPassesTheBody(t *testing.T) {
	f := newFixture(t)
	f.drafted(t)

	decode[Review](t, f.submit(t, map[string]any{"event": review.EventRequestChanges, "body": "Please add a test."}))

	if want := []string{`55 REQUEST_CHANGES "Please add a test."`}; !slices.Equal(f.gh.submits, want) {
		t.Errorf("submits = %v, want %v", f.gh.submits, want)
	}
}

// The agent relays the result to the user, so the handoff travels with it.
func TestSubmitReviewReportsTheHandoffOfABlockingReview(t *testing.T) {
	f := newFixture(t)
	f.svc.Cfg.Teams = []string{"haacked/core"}
	f.gh.requestedTeams = []string{"core"}
	f.drafted(t)

	out := decode[Review](t, f.submit(t, map[string]any{"event": review.EventRequestChanges}))

	if want := []string{"teams haacked/core", "unassign " + me}; !slices.Equal(f.gh.handoffs, want) {
		t.Errorf("handoffs = %q, want %q", f.gh.handoffs, want)
	}
	if want := "docket asked haacked/core to review it and removed you from its assignees"; out.Handoff != want {
		t.Errorf("handoff = %q, want %q", out.Handoff, want)
	}
}

func TestSubmitReviewReportsNoHandoffForANonBlockingComment(t *testing.T) {
	f := newFixture(t)
	f.drafted(t)

	out := decode[Review](t, f.submit(t, map[string]any{"event": review.EventComment}))

	if len(f.gh.handoffs) != 0 || out.Handoff != "" {
		t.Errorf("handoffs = %q, handoff = %q, want none", f.gh.handoffs, out.Handoff)
	}
}

func TestSubmitReviewRefusesAReviewStillRunning(t *testing.T) {
	f := newFixture(t)
	f.started(t)
	f.agents("working", "busy")

	refused(t, f.submit(t, map[string]any{"event": review.EventComment}), "no pending review")

	if len(f.gh.submits) != 0 {
		t.Errorf("submits = %v, want none", f.gh.submits)
	}
}

func TestSubmitReviewSaysWhenItCannotAskTheAgent(t *testing.T) {
	f := newFixture(t)
	f.drafted(t)
	f.runner.Errs = map[string]error{"agents --json": errors.New("claude is not responding")}

	refused(t, f.submit(t, map[string]any{"event": review.EventComment}), "could not ask", "claude is not responding")

	if len(f.gh.submits) != 0 {
		t.Errorf("submits = %v, want none", f.gh.submits)
	}
}

// A GitHub read that fails during the poll goes on the record, not on the poll's
// error. The draft may already be on GitHub, so the agent must hear why docket
// cannot tell rather than read that there is no draft.
func TestSubmitReviewSaysWhenItCannotReadGitHub(t *testing.T) {
	f := newFixture(t)
	f.drafted(t)
	f.gh.reviewsErr = errors.New("GitHub is not responding")

	res := f.submit(t, map[string]any{"event": review.EventComment})

	refused(t, res, "could not tell", "GitHub is not responding")
	omits(t, res, "no pending review")
	if len(f.gh.submits) != 0 {
		t.Errorf("submits = %v, want none", f.gh.submits)
	}
}

// claude starts docket mcp in the working directory of the session that called
// it. A review session that submits its own review from inside the clone keeps
// the clone. docket does not stop the session under it.
func TestSubmitReviewFromInsideTheCloneKeepsItForTheSession(t *testing.T) {
	f := newFixture(t)
	f.drafted(t)
	dir := f.records(t)[0].Dir
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("the review has no clone: %v", err)
	}
	f.svc.CallerDir = dir

	out := decode[Review](t, f.submit(t, map[string]any{"event": review.EventComment}))

	if out.State != string(review.StateSubmitted) || !strings.Contains(out.Error, "session is running in it") {
		t.Errorf("review = %+v, want submitted with the reason the archive waits", out)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("the clone was removed under the session running in it: %v", err)
	}
	if stops := f.ran("stop"); len(stops) != 0 {
		t.Errorf("docket ran %v, which ends the session that called it", stops)
	}

	res := f.start(t, nil)
	refused(t, res, "already on GitHub", "r on its row")
	omits(t, res, "start_review")
}

// A user can open a drafted row's session and leave it working, which puts the
// row back to reviewing with the draft's id. The session may then replace that
// draft. submit_review refuses rather than submit a draft nobody has seen.
func TestSubmitReviewRefusesADraftTheSessionReplaced(t *testing.T) {
	f := newFixture(t)
	f.drafted(t)
	f.listedOne(t)
	f.agents("working", "busy")
	if _, err := f.svc.AfterExit(t.Context(), f.records(t)[0], nil); err != nil {
		t.Fatalf("AfterExit: %v", err)
	}
	if got := f.records(t)[0]; got.State != review.StateReviewing || got.ReviewID != 55 {
		t.Fatalf("record is %q with review %d, want reviewing with review 55", got.State, got.ReviewID)
	}
	f.gh.reviews = nil
	f.gh.post(review.GHReview{ID: 56, State: review.StatePending})
	f.agents("working", "idle")

	refused(t, f.submit(t, map[string]any{"event": review.EventComment}), "no longer pending")

	if len(f.gh.submits) != 0 {
		t.Errorf("submits = %v, want none", f.gh.submits)
	}
}

// The session can submit the review itself before anything polls. The poll then
// archives the record, and the agent must not be sent to start_review.
func TestSubmitReviewSaysWhenTheReviewClosedWhileItRead(t *testing.T) {
	f := newFixture(t)
	f.started(t)
	now := time.Now()
	f.gh.post(review.GHReview{ID: 55, State: "COMMENTED", SubmittedAt: &now})
	f.agents("done", "idle")

	res := f.submit(t, map[string]any{"event": review.EventComment})

	refused(t, res, "archived")
	omits(t, res, "start_review")
}

// The same submission from inside the clone leaves the record submitted, because
// the archive waits for the session. Its error is that reason, not a failed read
// of GitHub.
func TestSubmitReviewFromInsideTheCloneSaysTheSessionsSubmissionIsOnGitHub(t *testing.T) {
	f := newFixture(t)
	f.started(t)
	f.svc.CallerDir = f.records(t)[0].Dir
	now := time.Now()
	f.gh.post(review.GHReview{ID: 55, State: "COMMENTED", SubmittedAt: &now})
	f.agents("done", "idle")

	res := f.submit(t, map[string]any{"event": review.EventComment})

	refused(t, res, "already on GitHub")
	omits(t, res, "could not tell", "start_review")
}

// docket reads the draft of a review session it opened in a terminal only when
// that session ends. submit_review must not tell that session there is no draft.
func TestSubmitReviewTellsAnInteractiveSessionWhenDocketReadsItsDraft(t *testing.T) {
	f := newFixture(t)
	ref, err := pr.ParseRef(pull, "")
	if err != nil {
		t.Fatal(err)
	}
	rec, _, err := f.svc.Prepare(t.Context(), ref, "claude", review.ModeInteractive, review.IntentReview, "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if _, _, err := f.svc.LaunchSpec(t.Context(), rec); err != nil {
		t.Fatalf("LaunchSpec: %v", err)
	}
	f.gh.post(review.GHReview{ID: 55, State: review.StatePending})

	res := f.submit(t, map[string]any{"event": review.EventComment})

	refused(t, res, "when that session ends")
	omits(t, res, "no pending review")
	if len(f.gh.submits) != 0 {
		t.Errorf("submits = %v, want none", f.gh.submits)
	}
}

func TestSubmitReviewRefusesAPullRequestDocketIsNotReviewing(t *testing.T) {
	f := newFixture(t)
	refused(t, f.submit(t, map[string]any{"event": review.EventComment}), "start_review")
}

func TestSubmitReviewRejectsAnEventGitHubDoesNotTake(t *testing.T) {
	f := newFixture(t)
	f.drafted(t)

	res := f.submit(t, map[string]any{"event": "LGTM"})

	refused(t, res)
	// Submit refuses the event too. The schema has to refuse it first.
	omits(t, res, "is not a review event")
	if len(f.gh.submits) != 0 {
		t.Errorf("submits = %v, want none", f.gh.submits)
	}
}

// The server has no tick, so each tool call reads an edit to config.toml before
// it runs.
func TestAToolCallReadsAnEditToConfigFirst(t *testing.T) {
	f := newFixture(t)
	account := f.useAccount(t, "account")

	f.started(t)

	records := f.records(t)
	if len(records) != 1 || records[0].ClaudeConfigDir != account {
		t.Errorf("records = %+v, want one under the account config.toml names now", records)
	}
}

// claude records trust in each account's own config, so the command the refusal
// names has to run under the record's account.
func TestStartReviewNamesTheTrustCommandUnderTheRecordsAccount(t *testing.T) {
	for _, name := range []string{"account", "an account", "it's", `back\slash`, `quo"te`} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			account := f.useAccount(t, name)
			f.launchFails("Workspace not trusted. Run `claude` in /x once and accept the trust prompt, then retry.\n")

			res := f.start(t, nil)

			want := exec.CommandSpec{
				Path: "claude",
				Args: []string{"--setting-sources", "user"},
				Set:  []string{"CLAUDE_CONFIG_DIR=" + account},
			}.Shell()
			refused(t, res, "`"+want+" ")
		})
	}
}

func TestAToolCallKeepsTheOldSettingsWhenConfigDoesNotLoad(t *testing.T) {
	f := newFixture(t)
	if err := os.WriteFile(f.svc.Paths.Config, []byte("claude_config_dir = \"relative\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	f.started(t)

	if records := f.records(t); len(records) != 1 || records[0].ClaudeConfigDir != "" {
		t.Errorf("records = %+v, want one started under the account docket read before", records)
	}
}
