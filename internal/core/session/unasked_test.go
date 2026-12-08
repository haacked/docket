package session

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/haacked/docket/internal/core/gh"
	"github.com/haacked/docket/internal/core/pr"
	"github.com/haacked/docket/internal/core/requests"
	"github.com/haacked/docket/internal/core/review"
)

// allUnasked lists every team's unasked rows in team order.
func allUnasked(f requests.Fetched) []requests.Candidate {
	var out []requests.Candidate
	for _, t := range f.Teams {
		out = append(out, t.Unasked...)
	}
	return out
}

func unaskedRefs(f requests.Fetched) []string {
	var refs []string
	for _, c := range allUnasked(f) {
		refs = append(refs, c.Ref.String())
	}
	return refs
}

// unaskedTeamRow sets up one row of PostHog/team-a that the user reviewed with
// a comment, whose head moved since, and that nobody asked the user to review
// again.
func unaskedTeamRow(t *testing.T) (*Service, *fakeGH, requests.PR) {
	t.Helper()
	svc, fake := candidateService(t)
	svc.Cfg.Teams = []string{"PostHog/team-a"}
	row := seedPR(teamRef(1), true)
	fake.requested[teamQuery("PostHog/team-a")] = []requests.PR{row}
	fake.requested[reviewedQuery] = []requests.PR{row}
	changedSince(fake, row.Ref)
	return svc, fake, row
}

// The section of team rows nobody re-requested shows by default, so the default
// refresh carries them without looking for re-review candidates.
func TestRequestsWithoutRereviewCarriesAnUnaskedTeamRow(t *testing.T) {
	svc, _, row := unaskedTeamRow(t)

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if got, want := unaskedRefs(f), []string{row.Ref.String()}; !slices.Equal(got, want) {
		t.Errorf("unasked = %v, want %v", got, want)
	}
	if len(f.Teams[0].PRs) != 0 {
		t.Errorf("team rows = %+v, want the unasked row kept out of the team's list", f.Teams[0].PRs)
	}
	if f.Rereview != nil {
		t.Errorf("rereview = %+v, want nil", f.Rereview)
	}
}

// The row keeps what the team's search returned, so the screen can draw it and
// mark it like any other row.
func TestAnUnaskedTeamRowKeepsWhatTheSearchReturned(t *testing.T) {
	svc, fake, row := unaskedTeamRow(t)
	row.Title, row.Author, row.Assignees = "Fix the flag cache", "alice", []string{"alice", "bob"}
	fake.requested[teamQuery("PostHog/team-a")] = []requests.PR{row}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if len(allUnasked(f)) != 1 {
		t.Fatalf("unasked = %+v, want one row", allUnasked(f))
	}
	got := allUnasked(f)[0].PR
	if got.Title != row.Title || got.Author != row.Author || !slices.Equal(got.Assignees, row.Assignees) || !got.UpdatedAt.Equal(row.UpdatedAt) {
		t.Errorf("unasked row = %+v, want %+v", got, row)
	}
}

// The row's clock is the age of the user's latest real review, because GitHub
// records no time for an ordinary push. A reply in a thread is not a real
// review, and the section shows no count.
func TestAnUnaskedTeamRowCarriesTheTimeOfTheLatestRealReviewAndNoCount(t *testing.T) {
	svc, fake, row := unaskedTeamRow(t)
	fake.reviewsFor[row.Ref] = []review.GHReview{
		reviewOf(review.StateCommented, "first", 48),
		reviewOf(review.StateChangesRequested, "old", 24),
		replyOf("old", 6),
	}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if len(allUnasked(f)) != 1 {
		t.Fatalf("unasked = %+v, want one row", allUnasked(f))
	}
	if got, want := allUnasked(f)[0].Changes, (requests.Changes{ReviewedAt: start.Add(-24 * time.Hour)}); got != want {
		t.Errorf("changes = %+v, want %+v", got, want)
	}
}

// The section costs no read beyond what the team check already makes: one
// search per query, and one read each of the reviews, the head, and the review
// requests. Counting commits would need a timeline read per row.
func TestAnUnaskedTeamRowCostsNoNewRead(t *testing.T) {
	svc, fake, _ := unaskedTeamRow(t)

	if _, err := svc.Requests(context.Background(), false); err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if want := []string{userQuery, teamQuery("PostHog/team-a"), reviewedQuery}; !slices.Equal(fake.searches, want) {
		t.Errorf("searches = %v, want %v", fake.searches, want)
	}
	if fake.reads != 1 || fake.infoReads != 1 || fake.eventReads != 1 {
		t.Errorf("read reviews %d, heads %d, and review requests %d times, want once each", fake.reads, fake.infoReads, fake.eventReads)
	}
	if fake.timelineReads != 0 {
		t.Errorf("read timelines %d times, want none", fake.timelineReads)
	}
}

// A team whose only rows nobody re-requested has no row that needs a reviewer,
// so docket reads none of its members. The failing read would show as an error
// on the team.
func TestATeamWhoseOnlyRowsAreUnaskedReadsNoMembers(t *testing.T) {
	svc, fake, _ := unaskedTeamRow(t)
	fake.membersErrs = map[string]error{"PostHog/team-a": errors.New("read the members of a team with no rows")}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if errs := errors.Join(f.Teams[0].Errs...); errs != nil || f.Teams[0].MembersUnknown {
		t.Errorf("team errs = %v and members unknown = %v, want neither", errs, f.Teams[0].MembersUnknown)
	}
}

// The re-review candidates leave out drafts, so the section carries a reviewed
// pull request that turned into a draft. The screen hides it until d like any
// other draft.
func TestADraftTeamRowNobodyReRequestedIsCarried(t *testing.T) {
	svc, fake, row := unaskedTeamRow(t)
	row.IsDraft = true
	fake.requested[teamQuery("PostHog/team-a")] = []requests.PR{row}
	fake.requested[reviewedQuery] = []requests.PR{row}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if len(allUnasked(f)) != 1 || !allUnasked(f)[0].IsDraft {
		t.Errorf("unasked = %+v, want the draft carried", allUnasked(f))
	}
}

// The check runs once for a pull request two teams' searches return, so the
// row is carried once.
func TestARowTwoTeamsListIsCarriedOnce(t *testing.T) {
	svc, fake, row := unaskedTeamRow(t)
	svc.Cfg.Teams = []string{"PostHog/team-a", "PostHog/team-b"}
	fake.requested[teamQuery("PostHog/team-b")] = []requests.PR{row}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if got, want := unaskedRefs(f), []string{row.Ref.String()}; !slices.Equal(got, want) {
		t.Errorf("unasked = %v, want %v", got, want)
	}
}

// A check that fails ends the checks of the team's rows. A row an earlier check
// found unasked is still carried, because that check finished.
func TestARowFoundUnaskedBeforeAFailedCheckIsCarried(t *testing.T) {
	svc, fake := candidateService(t)
	svc.Cfg.Teams = []string{"PostHog/team-a"}
	unasked := seedPR(teamRef(1), true)
	failing := seedPR(teamRef(2), true)
	fake.requested[teamQuery("PostHog/team-a")] = []requests.PR{unasked, failing}
	fake.requested[reviewedQuery] = []requests.PR{unasked, failing}
	changedSince(fake, unasked.Ref)
	fake.reviewErrs[failing.Ref] = errors.New("rate limited")

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if got, want := unaskedRefs(f), []string{unasked.Ref.String()}; !slices.Equal(got, want) {
		t.Errorf("unasked = %v, want %v", got, want)
	}
}

// Only a row the check found unasked is carried. A row someone asked for again,
// one the user reviewed at its head, one whose latest review approved, and one
// the user never reviewed are not. A request the user made, such as docket's
// hand back, does not count as asking again.
func TestOnlyARowTheCheckFoundUnaskedIsCarried(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(fake *fakeGH, p requests.PR)
		teamRows int
		unasked  int
	}{
		{"asked again by the author", func(fake *fakeGH, p requests.PR) {
			changedSince(fake, p.Ref)
			fake.requestEvents = []requests.RequestEvent{{Requester: "alice", Team: "PostHog/team-a", At: start.Add(-time.Hour)}}
		}, 1, 0},
		{"asked again only by the user's own hand back", func(fake *fakeGH, p requests.PR) {
			changedSince(fake, p.Ref)
			fake.requestEvents = []requests.RequestEvent{{Requester: "haacked", Team: "PostHog/team-a", At: start.Add(-time.Hour)}}
		}, 0, 1},
		{"reviewed at its head", func(fake *fakeGH, p requests.PR) {
			fake.reviewsFor[p.Ref] = []review.GHReview{reviewOf(review.StateCommented, "head", 24)}
			fake.infoFor[p.Ref] = gh.PRInfo{HeadRefName: "branch", HeadRefOid: "head"}
		}, 0, 0},
		{"approved before the head moved", func(fake *fakeGH, p requests.PR) {
			fake.reviewsFor[p.Ref] = []review.GHReview{reviewOf(review.StateApproved, "old", 24)}
			fake.infoFor[p.Ref] = gh.PRInfo{HeadRefName: "branch", HeadRefOid: "new"}
		}, 1, 0},
		{"never reviewed", func(*fakeGH, requests.PR) {}, 1, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, fake := candidateService(t)
			svc.Cfg.Teams = []string{"PostHog/team-a"}
			row := seedPR(teamRef(1), true)
			fake.requested[teamQuery("PostHog/team-a")] = []requests.PR{row}
			fake.requested[reviewedQuery] = []requests.PR{row}
			tt.setup(fake, row)

			f, err := svc.Requests(context.Background(), false)
			if err != nil {
				t.Fatalf("Requests: %v", err)
			}

			if len(allUnasked(f)) != tt.unasked {
				t.Errorf("unasked = %+v, want %d rows", allUnasked(f), tt.unasked)
			}
			if len(f.Teams[0].PRs) != tt.teamRows {
				t.Errorf("team rows = %+v, want %d", f.Teams[0].PRs, tt.teamRows)
			}
		})
	}
}

// A pull request the user's own search returned is never checked, so it is
// never carried, however its reviews read.
func TestAPullRequestAskedOfTheUserIsNotCarried(t *testing.T) {
	svc, fake, row := unaskedTeamRow(t)
	fake.requested[userQuery] = []requests.PR{row}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if len(allUnasked(f)) != 0 {
		t.Errorf("unasked = %+v, want none", allUnasked(f))
	}
}

// Looking for re-review candidates does not take a row out of the section.
// The candidate check skips the row, because the section already lists it.
func TestRequestsWithRereviewStillCarriesTheUnaskedTeamRow(t *testing.T) {
	svc, fake, row := unaskedTeamRow(t)

	f, err := svc.Requests(context.Background(), true)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if got, want := unaskedRefs(f), []string{row.Ref.String()}; !slices.Equal(got, want) {
		t.Errorf("unasked = %v, want %v", got, want)
	}
	if got := candidateRefs(f); len(got) != 0 {
		t.Errorf("candidates = %v, want none, because the row shows as unasked", got)
	}
	if fake.timelineReads != 0 {
		t.Errorf("read timelines %d times, want none", fake.timelineReads)
	}
}

// A team's requests leave out a bot's pull request that the user started, and
// the unasked section does too. A bot's pull request someone else started keeps
// its row and names its starter.
func TestAnUnaskedBotPullRequestTheUserStartedIsNotCarried(t *testing.T) {
	svc, fake := candidateService(t)
	svc.Cfg.Teams = []string{"PostHog/team-a"}
	mine, theirs := botPR(1, true), botPR(2, true)
	fake.requested[teamQuery("PostHog/team-a")] = []requests.PR{mine, theirs}
	fake.requested[reviewedQuery] = []requests.PR{mine, theirs}
	fake.firstAssignees = map[pr.Ref]string{mine.Ref: "Haacked", theirs.Ref: "pauldambra"}
	changedSince(fake, mine.Ref)
	changedSince(fake, theirs.Ref)

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	got := allUnasked(f)
	if len(got) != 1 || got[0].Ref != theirs.Ref || got[0].StartedBy != "pauldambra" {
		t.Errorf("unasked = %+v, want only #2, started by pauldambra", got)
	}
}

// The team search lists open pull requests, but one can close before the check
// reads its head. Its row would offer a review GitHub no longer wants.
func TestAnUnaskedRowThatClosedIsNotCarried(t *testing.T) {
	svc, fake, row := unaskedTeamRow(t)
	fake.infoFor[row.Ref] = gh.PRInfo{HeadRefName: "branch", HeadRefOid: "new", State: review.PRClosed}

	f, err := svc.Requests(context.Background(), false)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if got := unaskedRefs(f); len(got) != 0 {
		t.Errorf("unasked = %v, want none", got)
	}
	if len(f.Teams[0].PRs) != 0 {
		t.Errorf("team rows = %+v, want none", f.Teams[0].PRs)
	}
}

// A candidate read that fails ends the candidate checks. The row the team check
// found unasked stays in its section, because the team check already read
// everything the section needs.
func TestAFailedCandidateReadKeepsTheUnaskedTeamRow(t *testing.T) {
	svc, fake, row := unaskedTeamRow(t)
	other := seedPR(candRef(4), true)
	fake.requested[reviewedQuery] = []requests.PR{row, other}
	changedSince(fake, other.Ref)
	failure := errors.New("HTTP 403: secondary rate limit")
	fake.timelineErrs[other.Ref] = failure

	f, err := svc.Requests(context.Background(), true)
	if err != nil {
		t.Fatalf("Requests: %v", err)
	}

	if got, want := unaskedRefs(f), []string{row.Ref.String()}; !slices.Equal(got, want) {
		t.Errorf("unasked = %v, want %v", got, want)
	}
	if errs := f.Rereview.Errs; len(errs) != 1 || !errors.Is(errs[0], failure) {
		t.Errorf("rereview errs = %v, want one that wraps %v", errs, failure)
	}
}

// A check that fails leaves the first team the rows it did not reach. A later
// team that lists one of them can still finish its check, and the first team
// then no longer lists it as an ordinary row. A row the later team found
// unasked shows under the first team, because requests.Group counts a pull
// request under the first search that returned it.
func TestARowALaterTeamChecksLeavesTheTeamWhoseCheckFailed(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(fake *fakeGH, ref pr.Ref)
		unasked bool
	}{
		{"found unasked", func(fake *fakeGH, ref pr.Ref) { changedSince(fake, ref) }, true},
		{"found caught up", func(fake *fakeGH, ref pr.Ref) {
			fake.reviewsFor[ref] = []review.GHReview{reviewOf(review.StateCommented, "head", 24)}
			fake.infoFor[ref] = gh.PRInfo{HeadRefName: "branch", HeadRefOid: "head"}
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, fake := candidateService(t)
			svc.Cfg.Teams = []string{"PostHog/team-a", "PostHog/team-b"}
			failing := seedPR(teamRef(1), true)
			later := seedPR(teamRef(2), true)
			fake.requested[teamQuery("PostHog/team-a")] = []requests.PR{failing, later}
			fake.requested[teamQuery("PostHog/team-b")] = []requests.PR{later}
			fake.requested[reviewedQuery] = []requests.PR{failing, later}
			fake.reviewErrs[failing.Ref] = errors.New("rate limited")
			tt.setup(fake, later.Ref)

			f, err := svc.Requests(context.Background(), false)
			if err != nil {
				t.Fatalf("Requests: %v", err)
			}

			if rows := f.Teams[0].PRs; len(rows) != 1 || !rows[0].Ref.Equal(failing.Ref) {
				t.Errorf("team-a rows = %+v, want only #1, which docket could not check", rows)
			}
			if len(f.Teams[1].PRs) != 0 {
				t.Errorf("team-b rows = %+v, want none", f.Teams[1].PRs)
			}
			var wantUnasked []string
			if tt.unasked {
				wantUnasked = []string{later.Ref.String()}
			}
			if got := unaskedRefs(f); !slices.Equal(got, wantUnasked) {
				t.Errorf("unasked = %v, want %v", got, wantUnasked)
			}
			var found []string
			for _, s := range requests.Group(f, nil).Sections {
				for _, r := range s.Rows {
					if r.Ref.Equal(later.Ref) {
						found = append(found, fmt.Sprintf("section %d under %s", s.Kind, r.Team))
					}
				}
			}
			var want []string
			if tt.unasked {
				want = []string{fmt.Sprintf("section %d under PostHog/team-a", requests.NotRequested)}
			}
			if !slices.Equal(found, want) {
				t.Errorf("#2 shows as %v, want %v", found, want)
			}
		})
	}
}

// The head read already says the pull request merged or closed, so the check
// leaves the row out without reading the review requests. A failure of that
// read would otherwise keep the row and end the checks of the team's other
// rows.
func TestARowThatClosedIsLeftOutWithoutReadingTheReviewRequests(t *testing.T) {
	tests := []struct {
		name    string
		state   review.PRState
		reviews []review.GHReview
	}{
		{"merged after a comment", review.PRMerged, []review.GHReview{reviewOf(review.StateCommented, "old", 24)}},
		{"closed after a request for changes", review.PRClosed, []review.GHReview{reviewOf(review.StateChangesRequested, "old", 24)}},
		{"merged after an approval", review.PRMerged, []review.GHReview{reviewOf(review.StateApproved, "old", 24)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, fake, closed := unaskedTeamRow(t)
			next := seedPR(teamRef(2), true)
			fake.requested[teamQuery("PostHog/team-a")] = []requests.PR{closed, next}
			fake.requested[reviewedQuery] = []requests.PR{closed, next}
			fake.reviewsFor[closed.Ref] = tt.reviews
			fake.infoFor[closed.Ref] = gh.PRInfo{HeadRefName: "branch", HeadRefOid: "new", State: tt.state}
			fake.reviewsFor[next.Ref] = []review.GHReview{reviewOf(review.StateCommented, "head", 24)}
			fake.infoFor[next.Ref] = gh.PRInfo{HeadRefName: "branch", HeadRefOid: "head"}
			fake.requestEventsErr = errors.New("HTTP 403")

			f, err := svc.Requests(context.Background(), false)
			if err != nil {
				t.Fatalf("Requests: %v", err)
			}

			if len(f.Teams[0].PRs) != 0 || len(allUnasked(f)) != 0 {
				t.Errorf("team rows = %+v, unasked = %+v, want neither row listed", f.Teams[0].PRs, allUnasked(f))
			}
			if len(f.Teams[0].Errs) != 0 {
				t.Errorf("errs = %v, want none", f.Teams[0].Errs)
			}
			if fake.eventReads != 0 {
				t.Errorf("read the review requests %d times, want none", fake.eventReads)
			}
		})
	}
}
