package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haacked/docket/internal/core/clone"
	"github.com/haacked/docket/internal/core/config"
	"github.com/haacked/docket/internal/core/exec"
	"github.com/haacked/docket/internal/core/gh"
	"github.com/haacked/docket/internal/core/index"
	"github.com/haacked/docket/internal/core/pr"
	"github.com/haacked/docket/internal/core/requests"
	"github.com/haacked/docket/internal/core/review"
	"github.com/haacked/docket/internal/core/tier"
)

var (
	listed   = pr.Ref{Org: "posthog", Repo: "posthog", Number: 101}
	unlisted = pr.Ref{Org: "haacked", Repo: "docket", Number: 7}
	start    = time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
)

type fakeGH struct {
	login     string
	loginErr  error
	info      gh.PRInfo
	infoErr   error
	reviews   []review.GHReview
	reviewErr error
	submitted []submitCall
	submitErr error
	logins    int
	// reads counts the calls to Reviews. An assertion that docket did not read
	// GitHub has to count calls: the canned answer below is never written by
	// one, so comparing against it would pass however many were made.
	reads int
	// requested and requestErrs are the canned search answers, keyed by query.
	requested   map[string][]requests.PR
	requestErrs map[string]error
	searches    []string
	// teams and teamsErr are the canned answer to Teams.
	teams    []string
	teamsErr error
	// reviewsFor answers Reviews for one pull request, ahead of reviews.
	reviewsFor map[pr.Ref][]review.GHReview
	// reviewErrs fails Reviews for one pull request, ahead of reviewsFor.
	reviewErrs map[pr.Ref]error
	// members and membersErrs answer TeamMembers, keyed by team.
	members     map[string][]string
	membersErrs map[string]error
	// firstAssignees answers FirstAssignee for one pull request, and
	// firstAssigneeErrs fails it. eventReads counts the calls. assigners
	// records the assigner each call asked about.
	firstAssignees    map[pr.Ref]string
	firstAssigneeErrs map[pr.Ref]error
	eventReads        int
	assigners         []string
	// assigns records each Assign call as "ref login".
	assigns   []string
	assignErr error
	// unassigns records each Unassign call as "ref login". notAssigned makes
	// Unassign answer that the user was not an assignee.
	unassigns   []string
	unassignErr error
	notAssigned bool
	// comments answers ReviewComments, keyed by review id. commentReads counts
	// the calls.
	comments     map[int64][]string
	commentsErr  error
	commentReads int
	// requestEvents and requestEventsErr answer RequestEvents. eventReads
	// counts its calls too.
	requestEvents    []requests.RequestEvent
	requestEventsErr error
	// onRequestEvents runs at the start of each RequestEvents call.
	onRequestEvents func()
	// teamRequests records each RequestTeamReview call as "ref team,team".
	teamRequests   []string
	teamRequestErr error
	// infoFor answers PR for one pull request, ahead of info. infoErrs fails
	// it. infoReads counts the calls.
	infoFor   map[pr.Ref]gh.PRInfo
	infoErrs  map[pr.Ref]error
	infoReads int
	// timelines answers Timeline, keyed by pull request, and timelineErrs
	// fails it. timelineReads counts the calls.
	timelines     map[pr.Ref]requests.Timeline
	timelineErrs  map[pr.Ref]error
	timelineReads int
}

// submitCall is one POST to the reviews events endpoint.
type submitCall struct {
	ref   pr.Ref
	id    int64
	event string
	body  string
}

// ghStates maps a submission event to the state GitHub then reports the review
// in, which is what detection reads back.
var ghStates = map[string]string{
	review.EventApprove:        "APPROVED",
	review.EventComment:        "COMMENTED",
	review.EventRequestChanges: "CHANGES_REQUESTED",
}

func (f *fakeGH) Login(context.Context) (string, error) {
	f.logins++
	return f.login, f.loginErr
}

func (f *fakeGH) PR(_ context.Context, ref pr.Ref) (gh.PRInfo, error) {
	f.infoReads++
	if err, ok := f.infoErrs[ref]; ok {
		return gh.PRInfo{}, err
	}
	if info, ok := f.infoFor[ref]; ok {
		return info, f.infoErr
	}
	return f.info, f.infoErr
}

func (f *fakeGH) Timeline(_ context.Context, ref pr.Ref) (requests.Timeline, error) {
	f.timelineReads++
	return f.timelines[ref], f.timelineErrs[ref]
}

func (f *fakeGH) Reviews(_ context.Context, ref pr.Ref) ([]review.GHReview, error) {
	f.reads++
	if err, ok := f.reviewErrs[ref]; ok {
		return nil, err
	}
	if reviews, ok := f.reviewsFor[ref]; ok {
		return reviews, f.reviewErr
	}
	return f.reviews, f.reviewErr
}

func (f *fakeGH) Teams(context.Context) ([]string, error) { return f.teams, f.teamsErr }

func (f *fakeGH) ReviewRequests(_ context.Context, query string) ([]requests.PR, error) {
	f.searches = append(f.searches, query)
	return f.requested[query], f.requestErrs[query]
}

func (f *fakeGH) TeamMembers(_ context.Context, team string) ([]string, error) {
	return f.members[team], f.membersErrs[team]
}

func (f *fakeGH) FirstAssignee(_ context.Context, ref pr.Ref, assigner string) (string, error) {
	f.eventReads++
	f.assigners = append(f.assigners, assigner)
	return f.firstAssignees[ref], f.firstAssigneeErrs[ref]
}

func (f *fakeGH) Assign(_ context.Context, ref pr.Ref, login string) error {
	f.assigns = append(f.assigns, ref.String()+" "+login)
	return f.assignErr
}

func (f *fakeGH) Unassign(_ context.Context, ref pr.Ref, login string) (bool, error) {
	f.unassigns = append(f.unassigns, ref.String()+" "+login)
	if f.unassignErr != nil {
		return false, f.unassignErr
	}
	return !f.notAssigned, nil
}

func (f *fakeGH) ReviewComments(_ context.Context, _ pr.Ref, id int64) ([]string, error) {
	f.commentReads++
	return f.comments[id], f.commentsErr
}

func (f *fakeGH) RequestEvents(context.Context, pr.Ref) ([]requests.RequestEvent, error) {
	f.eventReads++
	if f.onRequestEvents != nil {
		f.onRequestEvents()
	}
	return f.requestEvents, f.requestEventsErr
}

func (f *fakeGH) RequestTeamReview(_ context.Context, ref pr.Ref, teams []string) error {
	f.teamRequests = append(f.teamRequests, ref.String()+" "+strings.Join(teams, ","))
	return f.teamRequestErr
}

// SubmitReview records the call and, on success, leaves the review the way
// GitHub does: no longer pending, with the time it was submitted.
func (f *fakeGH) SubmitReview(_ context.Context, ref pr.Ref, id int64, event, body string) error {
	f.submitted = append(f.submitted, submitCall{ref: ref, id: id, event: event, body: body})
	if f.submitErr != nil {
		return f.submitErr
	}
	for i := range f.reviews {
		if f.reviews[i].ID != id {
			continue
		}
		at := start.Add(time.Minute)
		f.reviews[i].State = ghStates[event]
		f.reviews[i].SubmittedAt = &at
	}
	return nil
}

type fakeGit struct {
	calls      []string
	repos      map[string]bool
	branches   map[string]string
	checkedOut string
	failAt     string
}

func newFakeGit() *fakeGit {
	return &fakeGit{repos: map[string]bool{}, branches: map[string]string{}}
}

func (f *fakeGit) record(name string) error {
	f.calls = append(f.calls, name)
	if f.failAt == name {
		return errors.New("git failed: " + name)
	}
	return nil
}

func (f *fakeGit) IsRepo(_ context.Context, dir string) bool { return f.repos[dir] }

func (f *fakeGit) Init(_ context.Context, dir string) error {
	if err := f.record("init " + dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f.repos[dir] = true
	return nil
}

func (f *fakeGit) RemoteAdd(_ context.Context, _, _, _ string) error { return f.record("remote") }
func (f *fakeGit) SymbolicRef(_ context.Context, _, _, _ string) error {
	return f.record("symbolic-ref")
}

func (f *fakeGit) FetchPR(_ context.Context, dir, _ string, _ int, _ string, _ int) error {
	if err := f.record("fetch"); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "README.md"), []byte("hi"), 0o644)
}

func (f *fakeGit) Checkout(_ context.Context, dir, branch string) error {
	if err := f.record("checkout"); err != nil {
		return err
	}
	f.repos[dir] = true
	f.branches[dir] = branch
	f.checkedOut = branch
	return nil
}

func (f *fakeGit) ResetHard(_ context.Context, _, _ string) error { return f.record("reset") }

func (f *fakeGit) CurrentBranch(_ context.Context, dir string) (string, error) {
	return f.branches[dir], nil
}

func (f *fakeGit) WorkTreeEmpty(_ context.Context, dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return true, nil
	}
	return len(entries) == 0, nil
}

func newService(t *testing.T, ghc *fakeGH, gitc *fakeGit) (*Service, config.Paths) {
	t.Helper()

	reviewCode := t.TempDir()
	localClone := t.TempDir()
	conf := "# a comment\n\nposthog/posthog  " + localClone + "\n"
	if err := os.WriteFile(filepath.Join(reviewCode, "repos.conf"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	gitc.repos[localClone] = true

	paths, err := config.NewPaths(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{ReviewCodeDir: reviewCode, DefaultEngine: "claude", DefaultRun: config.RunBackground, GitHubUser: ghc.login}
	svc := &Service{
		Runner: &exec.Fake{},
		Cfg:    cfg,
		Paths:  paths,
		Store:  index.New(paths.Index, paths.Lock),
		GH:     ghc,
		Git:    gitc,
		Cloner: clone.New(gitc, paths),
		Now:    func() time.Time { return start },
		NewID:  func() string { return "rec-1" },
	}
	return svc, paths
}

// sequentialIDs hands out ids in order, so a test can hold more than one record.
func sequentialIDs(svc *Service, ids ...string) {
	next := 0
	svc.NewID = func() string {
		id := ids[next]
		next++
		return id
	}
}

func prInfo() gh.PRInfo {
	info := gh.PRInfo{Number: 7, Title: "Add a thing", HeadRefName: "haacked/a-thing"}
	info.Author.Login = "someone"
	return info
}

func TestPrepareTier1MakesNoClone(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	gitc := newFakeGit()
	svc, paths := newService(t, ghc, gitc)

	rec, plan, err := svc.Prepare(context.Background(), listed, "claude", review.ModeInteractive, review.IntentReview, "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	if plan.Tier != tier.Tier1 {
		t.Errorf("tier = %v, want tier1", plan.Tier)
	}
	if rec.Dir != paths.Scratch {
		t.Errorf("dir = %q, want the scratch directory %q", rec.Dir, paths.Scratch)
	}
	if strings.Contains(strings.Join(gitc.calls, ","), "fetch") {
		t.Errorf("a tier-1 review fetched something: %v", gitc.calls)
	}
	if !gitc.repos[paths.Scratch] {
		t.Error("the scratch directory is not a git repository")
	}
	if plan.Worktree == "" {
		t.Error("a tier-1 plan should name the worktree review-code will provision")
	}
}

func TestPrepareTier2ClonesTheHead(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	gitc := newFakeGit()
	svc, paths := newService(t, ghc, gitc)

	rec, plan, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentReview, "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	if plan.Tier != tier.Tier2 {
		t.Errorf("tier = %v, want tier2", plan.Tier)
	}
	want := paths.CloneDir("haacked", "docket", 7)
	if rec.Dir != want {
		t.Errorf("dir = %q, want %q", rec.Dir, want)
	}
	if gitc.checkedOut != "haacked/a-thing" {
		t.Errorf("clone is on %q, want the head branch", gitc.checkedOut)
	}
}

func TestPrepareKeepsARecordWhenTheCloneFails(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	gitc := newFakeGit()
	gitc.failAt = "fetch"
	svc, _ := newService(t, ghc, gitc)

	if _, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentReview, ""); err == nil {
		t.Fatal("Prepare succeeded, want the fetch failure")
	}

	records, err := svc.Records()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	if records[0].State != review.StatePreparing {
		t.Errorf("state = %q, want preparing", records[0].State)
	}
	if records[0].Err == "" {
		t.Error("the record carries no error to retry from")
	}
}

func TestPrepareSnapshotsOnlySubmittedReviews(t *testing.T) {
	submitted := start.Add(-48 * time.Hour)
	ghc := &fakeGH{
		login: "haacked",
		info:  prInfo(),
		reviews: []review.GHReview{
			{ID: 1, User: review.GHUser{Login: "haacked"}, State: "APPROVED", SubmittedAt: &submitted},
			{ID: 2, User: review.GHUser{Login: "haacked"}, State: "PENDING"},
			{ID: 3, User: review.GHUser{Login: "someone"}, State: "APPROVED", SubmittedAt: &submitted},
		},
	}
	svc, _ := newService(t, ghc, newFakeGit())

	rec, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentReview, "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	if len(rec.PriorReviewIDs) != 1 || rec.PriorReviewIDs[0] != 1 {
		t.Errorf("prior review ids = %v, want just the submitted one", rec.PriorReviewIDs)
	}
}

func TestLaunchSpecRecordsTheSessionBeforeReturning(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())

	rec, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentReview, "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	launched, spec, err := svc.LaunchSpec(context.Background(), rec)
	if err != nil {
		t.Fatalf("LaunchSpec: %v", err)
	}

	if launched.State != review.StateReviewing {
		t.Errorf("state = %q, want reviewing", launched.State)
	}
	if !launched.StartedAt.Equal(start) {
		t.Errorf("started at %v, want %v", launched.StartedAt, start)
	}
	if spec.Path != "claude" || spec.Dir != rec.Dir {
		t.Errorf("spec = %s, want claude in %s", spec, rec.Dir)
	}
	line := spec.String()
	if !strings.Contains(line, "--session-id "+launched.SessionID) {
		t.Errorf("spec does not carry the session id: %s", line)
	}
	if !strings.Contains(line, "/review-code "+launched.URL+" --draft") {
		t.Errorf("spec does not run the review: %s", line)
	}

	records, err := svc.Records()
	if err != nil {
		t.Fatal(err)
	}
	if records[0].State != review.StateReviewing {
		t.Errorf("index state = %q, want reviewing", records[0].State)
	}
}

func TestLaunchSpecRefusesAMissingDirectory(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())

	rec, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentReview, "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if err := os.RemoveAll(rec.Dir); err != nil {
		t.Fatal(err)
	}

	if _, _, err := svc.LaunchSpec(context.Background(), rec); err == nil {
		t.Error("LaunchSpec accepted a directory that is gone")
	}
}

func launched(t *testing.T, svc *Service, ref pr.Ref) review.Record {
	t.Helper()
	rec, _, err := svc.Prepare(context.Background(), ref, "claude", review.ModeInteractive, review.IntentReview, "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	rec, _, err = svc.LaunchSpec(context.Background(), rec)
	if err != nil {
		t.Fatalf("LaunchSpec: %v", err)
	}
	return rec
}

func TestAfterExitArchivesAndDeletesTheCloneOnSubmission(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	rec := launched(t, svc, unlisted)

	at := start.Add(3 * time.Minute)
	ghc.reviews = []review.GHReview{
		{ID: 9, User: review.GHUser{Login: "haacked"}, State: "APPROVED", SubmittedAt: &at},
	}

	done, err := svc.AfterExit(context.Background(), rec, nil)
	if err != nil {
		t.Fatalf("AfterExit: %v", err)
	}

	if done.State != review.StateArchived {
		t.Fatalf("state = %q, want archived", done.State)
	}
	if done.ReviewID != 9 {
		t.Errorf("review id = %d, want 9", done.ReviewID)
	}
	if done.NotesPath == "" || !strings.HasSuffix(done.NotesPath, filepath.Join(".reviews", "haacked", "docket", "pr-7.md")) {
		t.Errorf("notes path = %q", done.NotesPath)
	}
	if _, err := os.Stat(rec.Dir); !os.IsNotExist(err) {
		t.Errorf("the clone at %s survived", rec.Dir)
	}
	if _, err := os.Stat(done.NotesPath); err == nil {
		t.Error("docket should not create the notes file itself")
	}
	if done.SubmittedAt == nil || !done.SubmittedAt.Equal(at) {
		t.Errorf("submitted at %v, want the time GitHub reported (%v)", done.SubmittedAt, at)
	}
	if done.ArchivedAt == nil {
		t.Error("the record carries no archived time")
	}

	// The archived event has to reach the log, not just the returned record.
	stored, err := svc.Records()
	if err != nil {
		t.Fatal(err)
	}
	if stored[0].State != review.StateArchived {
		t.Errorf("the stored record is %q, want archived", stored[0].State)
	}
}

func TestAfterExitKeepsTheCloneWhenOnlyADraftExists(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	rec := launched(t, svc, unlisted)

	ghc.reviews = []review.GHReview{
		{ID: 4, User: review.GHUser{Login: "haacked"}, State: "PENDING"},
	}

	done, err := svc.AfterExit(context.Background(), rec, nil)
	if err != nil {
		t.Fatalf("AfterExit: %v", err)
	}

	if done.State != review.StateDrafted {
		t.Errorf("state = %q, want drafted", done.State)
	}
	if done.ReviewID != 4 {
		t.Errorf("review id = %d, want 4", done.ReviewID)
	}
	if _, err := os.Stat(rec.Dir); err != nil {
		t.Errorf("the clone is gone, but the review is still a draft: %v", err)
	}
}

func TestAfterExitReportsUnreviewedAndCleansNothing(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	rec := launched(t, svc, unlisted)

	ghc.reviews = []review.GHReview{
		{ID: 5, User: review.GHUser{Login: "someone-else"}, State: "APPROVED", SubmittedAt: &start},
	}

	done, err := svc.AfterExit(context.Background(), rec, nil)
	if err != nil {
		t.Fatalf("AfterExit: %v", err)
	}

	if done.State != review.StateUnreviewed {
		t.Errorf("state = %q, want unreviewed", done.State)
	}
	if _, err := os.Stat(rec.Dir); err != nil {
		t.Errorf("nothing should have been cleaned up: %v", err)
	}
}

func TestAfterExitIgnoresAnOlderReviewOfMine(t *testing.T) {
	old := start.Add(-72 * time.Hour)
	ghc := &fakeGH{
		login: "haacked",
		info:  prInfo(),
		reviews: []review.GHReview{
			{ID: 1, User: review.GHUser{Login: "haacked"}, State: "COMMENTED", SubmittedAt: &old},
		},
	}
	svc, _ := newService(t, ghc, newFakeGit())
	rec := launched(t, svc, unlisted)

	done, err := svc.AfterExit(context.Background(), rec, nil)
	if err != nil {
		t.Fatalf("AfterExit: %v", err)
	}

	if done.State != review.StateUnreviewed {
		t.Errorf("state = %q, want unreviewed", done.State)
	}
}

func TestAfterExitRunsEvenWhenTheChildFailed(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	rec := launched(t, svc, unlisted)

	ghc.reviews = []review.GHReview{
		{ID: 6, User: review.GHUser{Login: "haacked"}, State: "PENDING"},
	}

	done, err := svc.AfterExit(context.Background(), rec, errors.New("exit status 130"))
	if err != nil {
		t.Fatalf("AfterExit: %v", err)
	}

	if done.State != review.StateDrafted {
		t.Errorf("state = %q, want drafted even after an interrupt", done.State)
	}
	if done.Err == "" {
		t.Error("the child's failure is not recorded")
	}
}

func TestAbandonCleansUpAndKeepsTheRecord(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	rec := launched(t, svc, unlisted)

	done, err := svc.Abandon(context.Background(), rec)
	if err != nil {
		t.Fatalf("Abandon: %v", err)
	}

	if done.State != review.StateAbandoned {
		t.Errorf("state = %q, want abandoned", done.State)
	}
	if _, err := os.Stat(rec.Dir); !os.IsNotExist(err) {
		t.Errorf("the clone at %s survived", rec.Dir)
	}

	records, err := svc.Records()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].State != review.StateAbandoned {
		t.Errorf("records = %+v, want one abandoned record", records)
	}
}

func TestAbandonLeavesATier1WorktreeAlone(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, paths := newService(t, ghc, newFakeGit())
	rec := launched(t, svc, listed)

	if _, err := svc.Abandon(context.Background(), rec); err != nil {
		t.Fatalf("Abandon: %v", err)
	}
	if _, err := os.Stat(paths.Scratch); err != nil {
		t.Errorf("the scratch directory was deleted: %v", err)
	}
}

func TestReconcileRereadsRecordsLeftMidSession(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	launched(t, svc, unlisted)

	ghc.reviews = []review.GHReview{
		{ID: 8, User: review.GHUser{Login: "haacked"}, State: "PENDING"},
	}

	records, err := svc.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	if records[0].State != review.StateDrafted {
		t.Errorf("state = %q, want drafted", records[0].State)
	}
}

func TestLoginIsCachedInConfig(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, paths := newService(t, ghc, newFakeGit())
	svc.Cfg.GitHubUser = ""

	for range 3 {
		if _, err := svc.Login(context.Background()); err != nil {
			t.Fatalf("Login: %v", err)
		}
	}

	if ghc.logins != 1 {
		t.Errorf("asked GitHub for the login %d times, want 1", ghc.logins)
	}
	cfg, err := config.Load(paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GitHubUser != "haacked" {
		t.Errorf("cached login = %q, want haacked", cfg.GitHubUser)
	}
}

func TestExplainResumeReportsWithoutRecording(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	rec := launched(t, svc, unlisted)

	before, err := svc.Records()
	if err != nil {
		t.Fatal(err)
	}

	spec, err := svc.ExplainResume(rec)
	if err != nil {
		t.Fatalf("ExplainResume: %v", err)
	}
	if !strings.Contains(spec.String(), "--resume "+rec.SessionID) {
		t.Errorf("spec = %s, want it to resume the stored session", spec)
	}

	after, err := svc.Records()
	if err != nil {
		t.Fatal(err)
	}
	if after[0].State != before[0].State || !after[0].StartedAt.Equal(before[0].StartedAt) {
		t.Error("ExplainResume changed the record")
	}
}

func TestExplainResumeFallsBackToAFreshReview(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	rec := launched(t, svc, unlisted)
	rec.SessionID = ""

	spec, err := svc.ExplainResume(rec)
	if err != nil {
		t.Fatalf("ExplainResume: %v", err)
	}
	if !strings.Contains(spec.String(), "/review-code "+rec.URL+" --draft") {
		t.Errorf("spec = %s, want a fresh review", spec)
	}
	// A real fallback mints a session id, so the reported command must carry one
	// too, or the dry run describes a command that is not the one that would run.
	if !strings.Contains(spec.String(), "--session-id ") {
		t.Errorf("spec = %s, want the session id a real fallback would mint", spec)
	}
}

func TestExplainResumeSaysSoWhenTheCloneIsGone(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	rec := launched(t, svc, unlisted)
	rec.Dir = filepath.Join(t.TempDir(), "deleted")

	if _, err := svc.ExplainResume(rec); err == nil {
		t.Error("ExplainResume reported a command for a clone that is gone, which a real resume would refuse")
	}
}

func TestRefreshAllReReadsEveryRecordWhoseSessionIsOver(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())

	sequentialIDs(svc, "rec-1", "rec-2")
	first := launched(t, svc, unlisted)
	second := launched(t, svc, listed)

	ghc.reviews = []review.GHReview{
		{ID: 11, User: review.GHUser{Login: "haacked"}, State: "PENDING"},
	}
	if _, err := svc.AfterExit(context.Background(), first, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AfterExit(context.Background(), second, nil); err != nil {
		t.Fatal(err)
	}

	records, err := svc.RefreshAll(context.Background())
	if err != nil {
		t.Fatalf("RefreshAll: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("records = %d, want 2", len(records))
	}
	for _, rec := range records {
		if rec.State != review.StateDrafted {
			t.Errorf("%s state = %q, want drafted", rec.ID, rec.State)
		}
	}
}

func TestReconcileLeavesSettledRecordsAlone(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	rec := launched(t, svc, unlisted)

	ghc.reviews = []review.GHReview{{ID: 12, User: review.GHUser{Login: "haacked"}, State: "PENDING"}}
	if _, err := svc.AfterExit(context.Background(), rec, nil); err != nil {
		t.Fatal(err)
	}

	ghc.reviews = nil
	records, err := svc.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if records[0].State != review.StateDrafted {
		t.Errorf("state = %q, want the drafted record left as it was", records[0].State)
	}
}

// TestRefreshRefusesARecordThatNeverStartedASession guards the false-submission
// bug: a record left in preparing has a zero StartedAt and no PriorReviewIDs, so
// Decide reads any earlier review of mine on that pull request as this session's
// and Archive then deletes the clone and closes the row.
func TestRefreshRefusesARecordThatNeverStartedASession(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	gitc := newFakeGit()
	gitc.failAt = "fetch"
	svc, _ := newService(t, ghc, gitc)

	if _, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentReview, ""); err == nil {
		t.Fatal("Prepare succeeded, want the fetch failure")
	}
	records, err := svc.Records()
	if err != nil {
		t.Fatal(err)
	}
	stuck := records[0]

	// A review the user left on this pull request weeks before docket ran.
	old := start.Add(-30 * 24 * time.Hour)
	ghc.reviews = []review.GHReview{
		{ID: 42, User: review.GHUser{Login: "haacked"}, State: "APPROVED", SubmittedAt: &old},
	}

	got, err := svc.Refresh(context.Background(), stuck)
	if err == nil {
		t.Error("Refresh detected against a record with no session, want it refused")
	}
	if got.State != review.StatePreparing {
		t.Errorf("state = %q, want it left at preparing", got.State)
	}

	after, err := svc.Records()
	if err != nil {
		t.Fatal(err)
	}
	if after[0].State != review.StatePreparing {
		t.Errorf("the stored record is %q, want preparing: an old review was read as this session's submission", after[0].State)
	}
	if after[0].ReviewID != 0 {
		t.Errorf("review id = %d, want none: review 42 predates this record", after[0].ReviewID)
	}
}

// TestRefreshAllRetriesARecordStuckAtSubmitted covers the record whose archiving
// did not finish. It is invisible to the user unless the dashboard lists it and
// the refresh predicate matches it.
func TestRefreshAllRetriesARecordStuckAtSubmitted(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	rec := launched(t, svc, unlisted)

	at := start.Add(3 * time.Minute)
	ghc.reviews = []review.GHReview{
		{ID: 9, User: review.GHUser{Login: "haacked"}, State: "APPROVED", SubmittedAt: &at},
	}
	rec.State = review.StateSubmitted
	if err := svc.append(rec); err != nil {
		t.Fatal(err)
	}

	records, err := svc.RefreshAll(context.Background())
	if err != nil {
		t.Fatalf("RefreshAll: %v", err)
	}
	if records[0].State != review.StateArchived {
		t.Errorf("state = %q, want RefreshAll to retry the archive", records[0].State)
	}
}

func TestPrepareRefusesAPullRequestThatIsAlreadyOpen(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, paths := newService(t, ghc, newFakeGit())

	if _, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentReview, ""); err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	if _, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentReview, ""); err == nil {
		t.Fatal("Prepare made a second record for a pull request already open; abandoning either deletes the clone the other uses")
	}

	records, err := svc.Records()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Errorf("records = %d, want the one already open", len(records))
	}
	if _, err := os.Stat(paths.CloneDir("haacked", "docket", 7)); err != nil {
		t.Errorf("the first review's clone is gone: %v", err)
	}
}

func TestPrepareAllowsAReviewAfterTheEarlierOneClosed(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())

	first, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentReview, "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if _, err := svc.Abandon(context.Background(), first); err != nil {
		t.Fatalf("Abandon: %v", err)
	}

	if _, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentReview, ""); err != nil {
		t.Errorf("Prepare refused a pull request whose earlier review was abandoned: %v", err)
	}
}

func TestResumeSpecReopensTheStoredSessionAndOpensANewWindow(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	rec := launched(t, svc, unlisted)

	// A review the user submitted between the first session and this resume.
	between := start.Add(time.Hour)
	ghc.reviews = []review.GHReview{
		{ID: 77, User: review.GHUser{Login: "haacked"}, State: "APPROVED", SubmittedAt: &between},
	}
	svc.Now = func() time.Time { return start.Add(2 * time.Hour) }

	resumed, spec, err := svc.ResumeSpec(context.Background(), rec)
	if err != nil {
		t.Fatalf("ResumeSpec: %v", err)
	}

	if !strings.Contains(spec.String(), "--resume "+rec.SessionID) {
		t.Errorf("spec = %s, want it to resume the stored session", spec)
	}
	if resumed.State != review.StateReviewing {
		t.Errorf("state = %q, want reviewing", resumed.State)
	}
	if !resumed.StartedAt.Equal(start.Add(2 * time.Hour)) {
		t.Errorf("started at %v, want the resume's own clock: the detection window has to move or an older submission archives the record", resumed.StartedAt)
	}
	// The re-snapshot is what stops review 77 reading as this session's work.
	if !slices.Contains(resumed.PriorReviewIDs, int64(77)) {
		t.Errorf("prior review ids = %v, want the review submitted since the last session", resumed.PriorReviewIDs)
	}

	stored, err := svc.Records()
	if err != nil {
		t.Fatal(err)
	}
	if stored[0].State != review.StateReviewing {
		t.Errorf("the stored record is %q, want the session recorded before the command ran", stored[0].State)
	}
}

func TestResumeSpecStartsFreshWhenThereIsNoSessionToResume(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	rec := launched(t, svc, unlisted)
	rec.SessionID = ""

	resumed, spec, err := svc.ResumeSpec(context.Background(), rec)
	if err != nil {
		t.Fatalf("ResumeSpec: %v", err)
	}
	if !strings.Contains(spec.String(), "/review-code "+rec.URL+" --draft") {
		t.Errorf("spec = %s, want a fresh review", spec)
	}
	if resumed.SessionID == "" {
		t.Error("the fallback did not keep the session id it minted, so the next resume has nothing to reopen")
	}
	if !strings.Contains(spec.String(), resumed.SessionID) {
		t.Errorf("spec = %s, want it to carry the minted session id %q", spec, resumed.SessionID)
	}
}

func TestExplainReportsWithoutProvisioningOrRecording(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	gitc := newFakeGit()
	svc, paths := newService(t, ghc, gitc)

	plan, spec, err := svc.Explain(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentReview, "")
	if err != nil {
		t.Fatalf("Explain: %v", err)
	}
	if plan.Tier != tier.Tier2 {
		t.Errorf("tier = %v, want tier2", plan.Tier)
	}
	if !strings.Contains(spec.String(), "/review-code "+unlisted.URL()+" --draft") {
		t.Errorf("spec = %s, want the command a real start would run", spec)
	}

	records, err := svc.Records()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 0 {
		t.Errorf("Explain recorded %d records, want none", len(records))
	}
	if _, err := os.Stat(paths.CloneDir("haacked", "docket", 7)); !os.IsNotExist(err) {
		t.Error("Explain provisioned a clone")
	}
	if strings.Contains(strings.Join(gitc.calls, ","), "fetch") {
		t.Errorf("Explain fetched something: %v", gitc.calls)
	}
}

func TestPrepareRefusesTheSamePullRequestInADifferentCase(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())

	if _, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentReview, ""); err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	// GitHub resolves an owner and a repository without case, so this is the same
	// pull request and the same clone directory.
	shouted := pr.Ref{Org: strings.ToUpper(unlisted.Org), Repo: strings.ToUpper(unlisted.Repo), Number: unlisted.Number}
	if _, _, err := svc.Prepare(context.Background(), shouted, "claude", review.ModeInteractive, review.IntentReview, ""); err == nil {
		t.Fatal("Prepare opened a second record for the same pull request under a different case")
	}

	records, err := svc.Records()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Errorf("records = %d, want the one already open", len(records))
	}
}

func TestResumeSpecRefusesWhenTheReviewSnapshotCannotRefresh(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	rec := launched(t, svc, unlisted)

	before, err := svc.Records()
	if err != nil {
		t.Fatal(err)
	}

	// GitHub is unreachable at resume. Keeping the old snapshot would let detection
	// read a review submitted since the last session as this session's own.
	ghc.reviewErr = errors.New("dial tcp: lookup api.github.com: no such host")

	if _, _, err := svc.ResumeSpec(context.Background(), rec); err == nil {
		t.Fatal("ResumeSpec launched with a stale review snapshot")
	}

	after, err := svc.Records()
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) || after[0].StartedAt != before[0].StartedAt {
		t.Error("a refused resume still recorded a new detection window")
	}
}

// teamQuery is the search for a team's review requests, which leaves out the
// user's own pull requests.
func teamQuery(team string) string {
	return "team-review-requested:" + team + " -author:haacked"
}

// reviewedQuery is the one search for the pull requests the user has reviewed,
// which every team's results are checked against.
const reviewedQuery = "reviewed-by:haacked -author:haacked"

// approvedAt is a review of mine that approved commit.
func approvedAt(commit string) review.GHReview {
	return review.GHReview{User: review.GHUser{Login: "haacked"}, State: "APPROVED", CommitID: commit}
}

// CODEOWNERS asks the author's own team to review the author's pull request.
// GitHub never asks the author directly, so only the team searches leave out the
// user's own pull requests.
func TestRequestsSearchesForTheUserAndThenEachTeamInOrder(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())
	svc.Cfg.Teams = []string{"PostHog/team-a", "PostHog/team-b"}
	mine := requests.PR{Ref: pr.Ref{Org: "o", Repo: "r", Number: 1}}
	teamB := requests.PR{Ref: pr.Ref{Org: "o", Repo: "r", Number: 2}}
	fake.requested = map[string][]requests.PR{
		"user-review-requested:haacked": {mine},
		teamQuery("PostHog/team-b"):     {teamB},
	}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	want := []string{
		"user-review-requested:haacked",
		teamQuery("PostHog/team-a"),
		teamQuery("PostHog/team-b"),
		reviewedQuery,
	}
	if !slices.Equal(fake.searches, want) {
		t.Errorf("searches = %v, want %v", fake.searches, want)
	}
	if f.Login != "haacked" {
		t.Errorf("login = %q, want haacked for requests.Group to find the user's assignments", f.Login)
	}
	if len(f.Mine) != 1 || f.Mine[0].Ref != mine.Ref {
		t.Errorf("mine = %v", f.Mine)
	}
	if len(f.Teams) != 2 || f.Teams[0].Slug != "PostHog/team-a" || len(f.Teams[1].PRs) != 1 {
		t.Errorf("teams = %+v", f.Teams)
	}
}

func TestTeamSearchesLeaveOutThePullRequestsTheUserIsCaughtUpOn(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())
	svc.Cfg.Teams = []string{"PostHog/team-a"}
	caughtUp := requests.PR{Ref: pr.Ref{Org: "o", Repo: "r", Number: 1}}
	pushedSince := requests.PR{Ref: pr.Ref{Org: "o", Repo: "r", Number: 2}}
	unreviewed := requests.PR{Ref: pr.Ref{Org: "o", Repo: "r", Number: 3}}
	fake.requested = map[string][]requests.PR{
		teamQuery("PostHog/team-a"): {caughtUp, pushedSince, unreviewed},
		reviewedQuery:               {caughtUp, pushedSince},
	}
	fake.info = gh.PRInfo{HeadRefOid: "head"}
	fake.reviewsFor = map[pr.Ref][]review.GHReview{
		caughtUp.Ref:    {approvedAt("head")},
		pushedSince.Ref: {approvedAt("older")},
	}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if len(f.Teams) != 1 || errors.Join(f.Teams[0].Errs...) != nil {
		t.Fatalf("teams = %+v, want one with no error", f.Teams)
	}
	var got []int
	for _, p := range f.Teams[0].PRs {
		got = append(got, p.Ref.Number)
	}
	if !slices.Equal(got, []int{2, 3}) {
		t.Errorf("team rows = %v, want #2 and #3", got)
	}
	if fake.reads != 2 {
		t.Errorf("read reviews %d times, want one for each pull request the user reviewed", fake.reads)
	}
}

// GitHub allows 30 searches a minute, so the reviewed-by search runs once for
// all the teams and only when a team has something to check.
func TestRequestsSearchesForReviewedPullRequestsOnceForAllTeams(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())
	svc.Cfg.Teams = []string{"PostHog/team-a", "PostHog/team-b", "PostHog/team-c"}
	fake.requested = map[string][]requests.PR{
		teamQuery("PostHog/team-a"): {{Ref: pr.Ref{Org: "o", Repo: "r", Number: 1}}},
		teamQuery("PostHog/team-b"): {{Ref: pr.Ref{Org: "o", Repo: "r", Number: 2}}},
	}

	if _, err := svc.Requests(context.Background(), false); err != nil {
		t.Fatalf("Requests: %v", err)
	}

	n := 0
	for _, q := range fake.searches {
		if q == reviewedQuery {
			n++
		}
	}
	if n != 1 {
		t.Errorf("reviewed-by searches = %d, want 1 in %v", n, fake.searches)
	}

	fake.searches = nil
	svc.Cfg.Teams = []string{"PostHog/team-c"}
	if _, err := svc.Requests(context.Background(), false); err != nil {
		t.Fatalf("Requests: %v", err)
	}
	if slices.Contains(fake.searches, reviewedQuery) {
		t.Errorf("searched for reviewed pull requests with no team rows to check: %v", fake.searches)
	}
}

// requests.Group counts a pull request only under the first search that
// returned it, so a check of one the user's own search or an earlier team's
// search returned would cost calls and change nothing on the screen.
func TestRequestsChecksAPullRequestOnceAndNeverOneAskedOfTheUser(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())
	svc.Cfg.Teams = []string{"PostHog/team-a", "PostHog/team-b"}
	askedOfMe := requests.PR{Ref: pr.Ref{Org: "o", Repo: "r", Number: 1}}
	caughtUp := requests.PR{Ref: pr.Ref{Org: "o", Repo: "r", Number: 2}}
	fake.requested = map[string][]requests.PR{
		"user-review-requested:haacked": {askedOfMe},
		teamQuery("PostHog/team-a"):     {askedOfMe, caughtUp},
		teamQuery("PostHog/team-b"):     {askedOfMe, caughtUp},
		reviewedQuery:                   {askedOfMe, caughtUp},
	}
	fake.info = gh.PRInfo{HeadRefOid: "head"}
	fake.reviews = []review.GHReview{approvedAt("head")}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if fake.reads != 1 {
		t.Errorf("read reviews %d times, want one, for #2", fake.reads)
	}
	for _, team := range f.Teams {
		if slices.ContainsFunc(team.PRs, func(p requests.PR) bool { return p.Ref.Equal(caughtUp.Ref) }) {
			t.Errorf("%s lists #2, which the user is caught up on", team.Slug)
		}
	}
}

// A row must not vanish because docket could not tell whether the user has seen
// it. The team keeps every row and says why the list may hold ones already
// reviewed.
func TestATeamWhoseCheckFailsKeepsItsRowsAndSaysWhy(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(*fakeGH, error)
	}{
		{"the reviewed-by search", func(f *fakeGH, err error) {
			f.requestErrs = map[string]error{reviewedQuery: err}
		}},
		{"the pull request's head", func(f *fakeGH, err error) { f.infoErr = err }},
		{"the pull request's reviews", func(f *fakeGH, err error) { f.reviewErr = err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeGH{login: "haacked"}
			svc, _ := newService(t, fake, newFakeGit())
			svc.Cfg.Teams = []string{"PostHog/team-a"}
			reviewed := requests.PR{Ref: pr.Ref{Org: "o", Repo: "r", Number: 1}}
			fake.requested = map[string][]requests.PR{
				teamQuery("PostHog/team-a"): {reviewed},
				reviewedQuery:               {reviewed},
			}
			fake.info = gh.PRInfo{HeadRefOid: "head"}
			fake.reviews = []review.GHReview{approvedAt("head")}
			failure := errors.New("rate limited")
			tc.fail(fake, failure)

			f, err := svc.Requests(context.Background(), false)
			if err != nil {
				t.Fatalf("Requests: %v", err)
			}

			if len(f.Teams) != 1 || len(f.Teams[0].PRs) != 1 {
				t.Fatalf("teams = %+v, want the row kept", f.Teams)
			}
			if !errors.Is(errors.Join(f.Teams[0].Errs...), failure) {
				t.Errorf("err = %v, want the check's failure", errors.Join(f.Teams[0].Errs...))
			}
		})
	}
}

// A check that fails keeps the rows docket could not check. A row an earlier
// check found the user caught up on stays out, because docket did tell.
func TestAFailedCheckStillLeavesOutThePullRequestsFoundCaughtUp(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())
	svc.Cfg.Teams = []string{"PostHog/team-a"}
	caughtUp := requests.PR{Ref: pr.Ref{Org: "o", Repo: "r", Number: 1}}
	failing := requests.PR{Ref: pr.Ref{Org: "o", Repo: "r", Number: 2}}
	fake.requested = map[string][]requests.PR{
		teamQuery("PostHog/team-a"): {caughtUp, failing},
		reviewedQuery:               {caughtUp, failing},
	}
	fake.info = gh.PRInfo{HeadRefOid: "head"}
	fake.reviews = []review.GHReview{approvedAt("head")}
	failure := errors.New("rate limited")
	fake.reviewErrs = map[pr.Ref]error{failing.Ref: failure}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if len(f.Teams) != 1 || !errors.Is(errors.Join(f.Teams[0].Errs...), failure) {
		t.Fatalf("teams = %+v, want one with the check's failure", f.Teams)
	}
	if rows := f.Teams[0].PRs; len(rows) != 1 || !rows[0].Ref.Equal(failing.Ref) {
		t.Errorf("rows = %+v, want only #2, which docket could not check", rows)
	}
}

// requests.Group lists a pull request under the first team that has it, so a
// later team does not check again a pull request whose check failed. A second
// failure would end the later team's other checks.
func TestAPullRequestWhoseCheckFailedIsNotCheckedAgain(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())
	svc.Cfg.Teams = []string{"PostHog/team-a", "PostHog/team-b"}
	failing := requests.PR{Ref: pr.Ref{Org: "o", Repo: "r", Number: 1}}
	caughtUp := requests.PR{Ref: pr.Ref{Org: "o", Repo: "r", Number: 2}}
	fake.requested = map[string][]requests.PR{
		teamQuery("PostHog/team-a"): {failing},
		teamQuery("PostHog/team-b"): {failing, caughtUp},
		reviewedQuery:               {failing, caughtUp},
	}
	fake.info = gh.PRInfo{HeadRefOid: "head"}
	fake.reviews = []review.GHReview{approvedAt("head")}
	fake.reviewErrs = map[pr.Ref]error{failing.Ref: errors.New("rate limited")}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if fake.reads != 2 {
		t.Errorf("read reviews %d times, want one for each pull request", fake.reads)
	}
	if len(f.Teams) != 2 {
		t.Fatalf("teams = %+v, want two", f.Teams)
	}
	if b := f.Teams[1]; len(b.Errs) != 0 || len(b.PRs) != 1 || !b.PRs[0].Ref.Equal(failing.Ref) {
		t.Errorf("team-b = %+v, want #1 kept, #2 left out, and no error", b)
	}
}

// GitHub allows 30 searches a minute, so a failed reviewed-by search stands for
// every later team rather than running again for each.
func TestAFailedReviewedSearchStandsForEveryTeam(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())
	svc.Cfg.Teams = []string{"PostHog/team-a", "PostHog/team-b"}
	fake.requested = map[string][]requests.PR{
		teamQuery("PostHog/team-a"): {{Ref: pr.Ref{Org: "o", Repo: "r", Number: 1}}},
		teamQuery("PostHog/team-b"): {{Ref: pr.Ref{Org: "o", Repo: "r", Number: 2}}},
	}
	failure := errors.New("rate limited")
	fake.requestErrs = map[string]error{reviewedQuery: failure}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if len(f.Teams) != 2 {
		t.Fatalf("teams = %+v, want two", f.Teams)
	}
	for _, team := range f.Teams {
		if len(team.PRs) != 1 || !errors.Is(errors.Join(team.Errs...), failure) {
			t.Errorf("%s = %+v, want its row and the search's failure", team.Slug, team)
		}
	}
	n := 0
	for _, q := range fake.searches {
		if q == reviewedQuery {
			n++
		}
	}
	if n != 1 {
		t.Errorf("reviewed-by searches = %d, want 1 in %v", n, fake.searches)
	}
}

// A dry run may open the requests screen, so a search must not cache the login.
func TestRequestsLeavesTheConfigUntouchedWhenNoLoginIsCached(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, paths := newService(t, fake, newFakeGit())
	svc.Cfg.GitHubUser = ""

	if _, err := svc.Requests(context.Background(), false); err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if want := []string{"user-review-requested:haacked"}; !slices.Equal(fake.searches, want) {
		t.Errorf("searches = %v, want %v", fake.searches, want)
	}
	cfg, err := config.Load(paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GitHubUser != "" {
		t.Errorf("config.toml caches github_user %q, want nothing written", cfg.GitHubUser)
	}
}

// With no answer to the search that names the user, there is nothing to show.
func TestRequestsFailsWhenTheUsersSearchFails(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())
	fake.requestErrs = map[string]error{"user-review-requested:haacked": errors.New("rate limited")}

	if _, err := svc.Requests(context.Background(), false); err == nil {
		t.Error("Requests succeeded after the user's search failed")
	}
}

// GitHub answers 422 to a team it cannot resolve, so one misspelled slug in the
// config must not hide the requests every other search found.
func TestATeamSearchThatFailsKeepsEverySearchThatSucceeded(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())
	svc.Cfg.Teams = []string{"PostHog/team-a", "PostHog/typo", "PostHog/team-b"}
	mine := requests.PR{Ref: pr.Ref{Org: "o", Repo: "r", Number: 1}}
	teamB := requests.PR{Ref: pr.Ref{Org: "o", Repo: "r", Number: 2}}
	fake.requested = map[string][]requests.PR{
		"user-review-requested:haacked": {mine},
		teamQuery("PostHog/team-b"):     {teamB},
	}
	failure := errors.New("422")
	fake.requestErrs = map[string]error{teamQuery("PostHog/typo"): failure}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if len(f.Mine) != 1 {
		t.Errorf("mine = %v, want the user's request kept", f.Mine)
	}
	if len(f.Teams) != 3 {
		t.Fatalf("teams = %+v, want all three", f.Teams)
	}
	if !errors.Is(errors.Join(f.Teams[1].Errs...), failure) || f.Teams[1].Slug != "PostHog/typo" {
		t.Errorf("typo team = %+v, want it to carry the failure", f.Teams[1])
	}
	if errors.Join(f.Teams[2].Errs...) != nil || len(f.Teams[2].PRs) != 1 {
		t.Errorf("team after the failure = %+v, want it searched", f.Teams[2])
	}
}

// botPR is a pull request PostHog's self-driving bot opened. person marks one a
// person started from the inbox.
func botPR(number int, person bool) requests.PR {
	return requests.PR{Ref: pr.Ref{Org: "o", Repo: "r", Number: number}, Author: "posthog[bot]", Bot: true, PersonStarted: person}
}

func TestRequestsReadsTheMembersOfEachTeamWithRows(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())
	svc.Cfg.Teams = []string{"PostHog/team-a", "PostHog/team-b"}
	fake.requested = map[string][]requests.PR{
		teamQuery("PostHog/team-a"): {{Ref: pr.Ref{Org: "o", Repo: "r", Number: 1}}},
	}
	fake.members = map[string][]string{"PostHog/team-a": {"alice"}, "PostHog/team-b": {"bob"}}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if !slices.Equal(f.Teams[0].Members, []string{"alice"}) {
		t.Errorf("team-a members = %v, want alice", f.Teams[0].Members)
	}
	if f.Teams[1].Members != nil {
		t.Errorf("team-b members = %v, want none read for a team with no rows", f.Teams[1].Members)
	}
}

func TestATeamWhoseMembersCannotBeReadKeepsItsRowsAndSaysWhy(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())
	svc.Cfg.Teams = []string{"PostHog/team-a"}
	fake.requested = map[string][]requests.PR{
		teamQuery("PostHog/team-a"): {{Ref: pr.Ref{Org: "o", Repo: "r", Number: 1}}},
	}
	failure := errors.New("HTTP 403: needs read:org")
	fake.membersErrs = map[string]error{"PostHog/team-a": failure}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if !errors.Is(errors.Join(f.Teams[0].Errs...), failure) || len(f.Teams[0].PRs) != 1 || !f.Teams[0].MembersUnknown {
		t.Errorf("team = %+v, want its row kept, the failure on it, and its members unknown", f.Teams[0])
	}
}

// The bot assigns the person who started the pull request when it opens it. A
// pull request the bot started by itself needs no read, because no person owns
// it.
func TestRequestsReadsWhoStartedEachBotPullRequestAPersonStarted(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())
	svc.Cfg.Teams = []string{"PostHog/team-a", "PostHog/team-b"}
	started, auto := botPR(1, true), botPR(2, false)
	fake.requested = map[string][]requests.PR{
		teamQuery("PostHog/team-a"): {started, auto},
		teamQuery("PostHog/team-b"): {started},
	}
	fake.firstAssignees = map[pr.Ref]string{started.Ref: "pauldambra"}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if got := f.Teams[0].PRs[0].StartedBy; got != "pauldambra" {
		t.Errorf("started by = %q, want the first user the bot assigned", got)
	}
	if got := f.Teams[1].PRs[0].StartedBy; got != "pauldambra" {
		t.Errorf("second team's started by = %q, want pauldambra", got)
	}
	if got := f.Teams[0].PRs[1].StartedBy; got != "" {
		t.Errorf("auto-started pull request started by = %q, want nobody", got)
	}
	if fake.eventReads != 1 {
		t.Errorf("read the events %d times, want once for the pull request a person started", fake.eventReads)
	}
	if want := []string{"posthog[bot]"}; !slices.Equal(fake.assigners, want) {
		t.Errorf("asked about the assignments of %q, want the bot that opened the pull request", fake.assigners)
	}
}

// CODEOWNERS asks the team of whoever started a bot's pull request to review it,
// as it does for an author's own pull request.
func TestRequestsLeavesOutABotPullRequestTheUserStarted(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())
	svc.Cfg.Teams = []string{"PostHog/team-a"}
	mine, theirs := botPR(1, true), botPR(2, true)
	fake.requested = map[string][]requests.PR{teamQuery("PostHog/team-a"): {mine, theirs}}
	fake.firstAssignees = map[pr.Ref]string{mine.Ref: "Haacked", theirs.Ref: "pauldambra"}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if len(f.Teams[0].PRs) != 1 || f.Teams[0].PRs[0].Ref != theirs.Ref {
		t.Errorf("team rows = %+v, want only #2", f.Teams[0].PRs)
	}
}

func TestATeamWhoseStarterCannotBeReadKeepsItsRowsAndSaysWhy(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())
	svc.Cfg.Teams = []string{"PostHog/team-a"}
	broken, later := botPR(1, true), botPR(2, true)
	fake.requested = map[string][]requests.PR{teamQuery("PostHog/team-a"): {broken, later}}
	failure := errors.New("HTTP 502")
	fake.firstAssigneeErrs = map[pr.Ref]error{broken.Ref: failure}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	team := f.Teams[0]
	if !errors.Is(errors.Join(team.Errs...), failure) || !strings.Contains(errors.Join(team.Errs...).Error(), broken.Ref.String()) {
		t.Errorf("error = %v, want the failure naming %s", errors.Join(team.Errs...), broken.Ref)
	}
	if len(team.PRs) != 2 || team.PRs[0].StartedBy != "" || team.PRs[1].StartedBy != "" {
		t.Errorf("rows = %+v, want both kept with no starter", team.PRs)
	}
	if fake.eventReads != 1 {
		t.Errorf("read the events %d times, want the reads to stop at the first failure", fake.eventReads)
	}
}

func TestAssignAddsTheSignedInUser(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())

	if err := svc.Assign(context.Background(), listed); err != nil {
		t.Fatalf("Assign: %v", err)
	}

	if want := []string{listed.String() + " haacked"}; !slices.Equal(fake.assigns, want) {
		t.Errorf("assigns = %v, want %v", fake.assigns, want)
	}
}

// requests.Group lists a pull request that also names the user as the user's,
// so who started it changes nothing on the screen.
func TestRequestsReadsNoStarterForAPullRequestThatNamesTheUser(t *testing.T) {
	fake := &fakeGH{login: "haacked"}
	svc, _ := newService(t, fake, newFakeGit())
	svc.Cfg.Teams = []string{"PostHog/team-a"}
	both := botPR(1, true)
	fake.requested = map[string][]requests.PR{
		"user-review-requested:haacked": {both},
		teamQuery("PostHog/team-a"):     {both},
	}

	if _, err := svc.Requests(context.Background(), false); err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if fake.eventReads != 0 {
		t.Errorf("read the events %d times, want none", fake.eventReads)
	}
}
