package inbox

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/haacked/docket/internal/core/requests"
	"github.com/haacked/docket/internal/core/review"
	"github.com/haacked/docket/internal/tui/msg"
)

const unaskedTitle = "New commits, not re-requested"

// unaskedRow is a team pull request by alice that was updated 5 hours ago, that
// the user reviewed 3 days ago, and that nobody asked the user to review again.
// It carries no count of what landed.
func unaskedRow(number int) requests.Row {
	r := row(number, "")
	r.Author = "alice"
	r.UpdatedAt = drawnAt.Add(-5 * time.Hour)
	r.Changes = requests.Changes{ReviewedAt: drawnAt.Add(-72 * time.Hour)}
	return r
}

func coveredRow(number int) requests.Row {
	r := teamRow(number)
	r.Reviewer = "bob"
	return r
}

// withUnasked is what requests.Group returns after a search of the team o/team
// that did not look for re-review candidates.
func withUnasked(yours, needs, covered, unasked []requests.Row) requests.List {
	return requests.List{
		Sections: []requests.Section{
			{Kind: requests.Yours, Rows: yours},
			{Kind: requests.NeedsReviewer, Rows: needs},
			{Kind: requests.Covered, Rows: covered},
			{Kind: requests.NotRequested, Rows: unasked},
			{Kind: requests.RereviewExternal},
			{Kind: requests.RereviewMember},
		},
		Teams: 1,
	}
}

// unasked draws #1 under Yours, the team's #3 under Needs a reviewer, the
// covered #4, and #5, which nobody re-requested.
func unasked() Model {
	return drawn(withUnasked(rows(row(1, "")), rows(teamRow(3)), rows(coveredRow(4)), rows(unaskedRow(5))))
}

// inOrder fails the test unless view shows each of want after the one before.
func inOrder(t *testing.T, view string, want ...string) {
	t.Helper()
	at := 0
	for _, w := range want {
		i := strings.Index(view[at:], w)
		if i < 0 {
			t.Fatalf("the view does not show %q after the text before it:\n%s", w, view)
		}
		at += i + len(w)
	}
}

func TestTheUnaskedSectionShowsWithoutP(t *testing.T) {
	m := unasked()

	view := ansi.Strip(m.View())

	if m.ShowRereview {
		t.Fatal("the screen starts with the candidates shown")
	}
	inOrder(t, view, unaskedTitle+" (1)", "o/r#5")
}

func TestTheUnaskedSectionDrawsAfterTheTeamsSections(t *testing.T) {
	view := ansi.Strip(unasked().View())

	inOrder(t, view, "Yours (1)", "Needs a reviewer (1)", "Covered by a teammate (1)", unaskedTitle+" (1)", "o/r#5")
}

func TestTheUnaskedSectionDrawsBeforeTheCandidates(t *testing.T) {
	l := withUnasked(nil, nil, nil, rows(unaskedRow(5)))
	l.Sections[4].Rows = rows(candidateRow(7, twoCommits))
	l.Sections[5].Rows = rows(candidateRow(8, twoCommits))
	l.Rereview = true

	view := ansi.Strip(shown(t, drawn(l)).View())

	inOrder(t, view, unaskedTitle+" (1)", "o/r#5", "Changed since your review: outside contributors (1)", "o/r#7", "Changed since your review: org members (1)", "o/r#8")
}

// p toggles only the re-review candidates and c only the covered rows.
func TestPAndCLeaveTheUnaskedSectionShowing(t *testing.T) {
	for _, keys := range [][]string{{"p"}, {"p", "p"}, {"c"}, {"c", "c"}, {"p", "c"}} {
		m := unasked()
		for _, k := range keys {
			m, _ = m.Update(key(k))
		}

		if view := ansi.Strip(m.View()); !strings.Contains(view, unaskedTitle+" (1)") || !strings.Contains(view, "o/r#5") {
			t.Errorf("after %v the unasked section is missing:\n%s", keys, view)
		}
	}
}

// The row's clock is the age of the user's review. Counting what landed would
// need a timeline read per row, so the row claims no count, not even that the
// head moved.
func TestAnUnaskedRowSaysWhenYouReviewedAndNoCount(t *testing.T) {
	line := lineOf(t, ansi.Strip(unasked().View()), 5)

	if !strings.Contains(line, "· alice · ") || !strings.Contains(line, "reviewed 3d ago") {
		t.Errorf("#5 = %q, want its author and %q", line, "reviewed 3d ago")
	}
	for _, count := range []string{"commit", "force push", "head moved"} {
		if strings.Contains(line, count) {
			t.Errorf("#5 = %q, want no %q", line, count)
		}
	}
}

// An unasked row is a team's request, not one that names the user.
func TestAnUnaskedRowClaimsNoRequest(t *testing.T) {
	line := lineOf(t, ansi.Strip(unasked().View()), 5)

	if strings.Contains(line, "asked you") {
		t.Errorf("#5 = %q, want it to claim no request", line)
	}
}

// styledLineOf is lineOf for a view that still carries its styles. It fails the
// test when the view draws no row for the pull request.
func styledLineOf(t *testing.T, view string, n int) string {
	t.Helper()
	for _, l := range strings.Split(view, "\n") {
		if strings.Contains(ansi.Strip(l), fmt.Sprintf("o/r#%d ", n)) {
			return l
		}
	}
	t.Fatalf("no line for #%d:\n%s", n, view)
	return ""
}

// The section is drawn faint, because nobody asked for the review. The row
// under the cursor stays faint too.
func TestAnUnaskedRowIsDrawnFaint(t *testing.T) {
	for _, selected := range []bool{false, true} {
		m := unasked()
		m.Styles = Styles{Dim: lipgloss.NewStyle().Faint(true), Selected: lipgloss.NewStyle().Bold(true)}
		if selected {
			m, _ = m.Update(key("G"))
		}

		line := styledLineOf(t, m.View(), 5)
		// The metadata is always faint, so only the start of the line tells
		// whether the row itself is.
		if !strings.HasPrefix(line, "\x1b[2m") && !strings.HasPrefix(line, "\x1b[1;2m") && !strings.HasPrefix(line, "\x1b[2;1m") {
			t.Errorf("selected %v: #5 is not faint: %q", selected, line)
		}
	}
}

func TestARowAskedOfYouIsNotDrawnFaintBesideTheUnaskedSection(t *testing.T) {
	m := unasked()
	m.Styles = Styles{Dim: lipgloss.NewStyle().Faint(true)}
	m, _ = m.Update(key("G"))

	if line := styledLineOf(t, m.View(), 1); strings.HasPrefix(line, "\x1b[2m") {
		t.Errorf("#1 is faint: %q", line)
	}
}

// An empty section tells the user nothing, so the screen leaves it out, as it
// leaves out an empty covered section.
func TestTheViewLeavesOutAnEmptyUnaskedSection(t *testing.T) {
	view := ansi.Strip(drawn(withUnasked(rows(row(1, "")), rows(teamRow(3)), nil, nil)).View())

	if strings.Contains(view, unaskedTitle) {
		t.Errorf("the view draws an empty unasked section:\n%s", view)
	}
}

// unaskedWithDraft draws #5 and the draft #6 in the unasked section.
func unaskedWithDraft() Model {
	draft := unaskedRow(6)
	draft.IsDraft = true
	return drawn(withUnasked(rows(row(1, "")), nil, nil, rows(unaskedRow(5), draft)))
}

// A reviewed pull request that turned into a draft shows here once d shows
// drafts, as drafts do in every other section.
func TestAnUnaskedDraftIsHiddenUntilD(t *testing.T) {
	m := unaskedWithDraft()

	view := ansi.Strip(m.View())
	if strings.Contains(view, "o/r#6") {
		t.Errorf("the view shows the draft #6 before d:\n%s", view)
	}
	if !strings.Contains(view, unaskedTitle+" (1) · 1 draft hidden") {
		t.Errorf("the heading does not count the hidden draft:\n%s", view)
	}

	m, _ = m.Update(key("d"))

	if view := ansi.Strip(m.View()); !strings.Contains(view, "o/r#6") {
		t.Errorf("the view does not show the draft #6 after d:\n%s", view)
	}
}

func TestAnUnaskedSectionHoldingOnlyAHiddenDraftStillHeadsTheList(t *testing.T) {
	draft := unaskedRow(6)
	draft.IsDraft = true

	view := ansi.Strip(drawn(withUnasked(rows(row(1, "")), nil, nil, rows(draft))).View())

	if !strings.Contains(view, unaskedTitle+" (0) · 1 draft hidden") {
		t.Errorf("the heading does not say a draft is hidden:\n%s", view)
	}
}

func TestTheCursorReachesTheUnaskedRowsWithoutP(t *testing.T) {
	m, _ := unasked().Update(key("G"))

	if selected, _ := m.Selected(); selected.Ref.Number != 5 {
		t.Errorf("selected = %v, want the unasked #5", selected.Ref)
	}
}

func TestSpaceMarksAnUnaskedRow(t *testing.T) {
	m, _ := unasked().Update(key("G"))

	m, _ = m.Update(space)

	if !m.Marked[row(5, "").Ref.URL()] || len(m.Marked) != 1 {
		t.Errorf("marked = %v, want only #5", m.Marked)
	}
}

// The assign question counts an unasked row like any other row you are not
// assigned to.
func TestEnterWithAMarkedUnaskedRowAsksWhetherToAssignYou(t *testing.T) {
	m, _ := unasked().Update(key("G"))
	m, _ = m.Update(space)

	m, _ = m.Update(enter)

	if m.Unassigned != 1 {
		t.Errorf("unassigned = %d, want the unasked row counted", m.Unassigned)
	}
}

func TestEnterWithAMarkedUnaskedRowStartsABatchOfIt(t *testing.T) {
	m, _ := unasked().Update(key("G"))
	m, _ = m.Update(space)

	_, cmd := startMarked(m)

	got, ok := sent(t, cmd).(msg.StartBatch)
	if !ok {
		t.Fatalf("enter sent %#v, want StartBatch", cmd())
	}
	if want := []string{row(5, "").Ref.URL()}; !slices.Equal(got.URLs, want) {
		t.Errorf("URLs = %v, want %v", got.URLs, want)
	}
}

func TestEnterOnAnUnaskedRowPrefillsTheNewReviewScreen(t *testing.T) {
	m, _ := unasked().Update(key("G"))

	_, cmd := m.Update(enter)

	if got, want := sent(t, cmd), (msg.PrefillReview{URL: row(5, "").Ref.URL()}); got != want {
		t.Errorf("enter sent %#v, want %#v", got, want)
	}
}

func TestOOnAnUnaskedRowOpensThePullRequest(t *testing.T) {
	m, _ := unasked().Update(key("G"))

	_, cmd := m.Update(key("o"))

	if got, want := sent(t, cmd), (msg.OpenPullRequest{URL: row(5, "").Ref.URL()}); got != want {
		t.Errorf("o sent %#v, want %#v", got, want)
	}
}

// recordedUnasked draws #9, an unasked row that docket has a reviewing record
// for.
func recordedUnasked() Model {
	r := unaskedRow(9)
	r.State, r.RecordID = review.StateReviewing, "rec-9"
	return drawn(withUnasked(nil, nil, nil, rows(r)))
}

func TestAnUnaskedRowWithARecordCannotBeMarked(t *testing.T) {
	m, _ := recordedUnasked().Update(space)

	if len(m.Marked) != 0 {
		t.Errorf("marked = %v, want the row with a record refused", m.Marked)
	}
}

func TestEnterOnAnUnaskedRowWithARecordResumesIt(t *testing.T) {
	_, cmd := recordedUnasked().Update(enter)

	if got, want := sent(t, cmd), (msg.Resume{ID: "rec-9"}); got != want {
		t.Errorf("enter sent %#v, want %#v", got, want)
	}
}

func TestOOnAnUnaskedRowWithARecordOpensItsRecord(t *testing.T) {
	_, cmd := recordedUnasked().Update(key("o"))

	if got, want := sent(t, cmd), (msg.OpenOnGitHub{ID: "rec-9"}); got != want {
		t.Errorf("o sent %#v, want %#v", got, want)
	}
}

// c, d, and p change which rows are drawn above the cursor. The cursor stays on
// its pull request while that pull request is still drawn.
func TestATogglePressedOnAnUnaskedRowKeepsTheCursorOnIt(t *testing.T) {
	draft := teamRow(2)
	draft.IsDraft = true
	withCandidates := withUnasked(rows(row(1, "")), rows(draft, teamRow(3)), rows(coveredRow(4)), rows(unaskedRow(5)))
	withCandidates.Sections[4].Rows = rows(candidateRow(7, twoCommits))
	withCandidates.Rereview = true
	for _, keys := range [][]string{{"c"}, {"c", "c"}, {"d"}, {"d", "d"}, {"p"}, {"p", "c"}, {"p", "c", "c"}, {"c", "d", "p", "c", "d"}} {
		m := drawn(withCandidates)
		for m.Cursor < len(m.rows())-1 {
			m, _ = m.Update(key("j"))
		}
		if selected, _ := m.Selected(); selected.Ref.Number != 5 {
			t.Fatalf("selected = %v, want the unasked #5", selected.Ref)
		}

		for _, k := range keys {
			m, _ = m.Update(key(k))
		}
		_, cmd := m.Update(key("o"))

		if got, want := sent(t, cmd), (msg.OpenPullRequest{URL: row(5, "").Ref.URL()}); got != want {
			t.Errorf("after %v, o sent %#v, want %#v", keys, got, want)
		}
	}
}

// A candidate is drawn below the covered rows too, so c pressed on one keeps
// the cursor on it.
func TestCPressedOnACandidateKeepsTheCursorOnIt(t *testing.T) {
	l := withUnasked(rows(row(1, "")), nil, rows(coveredRow(4)), nil)
	l.Sections[4].Rows = rows(candidateRow(7, twoCommits))
	l.Rereview = true
	for _, keys := range [][]string{{"c"}, {"c", "c"}} {
		m, _ := shown(t, drawn(l)).Update(key("G"))

		for _, k := range keys {
			m, _ = m.Update(key(k))
		}

		if selected, _ := m.Selected(); selected.Ref.Number != 7 {
			t.Errorf("after %v, selected = %v, want the candidate #7", keys, selected.Ref)
		}
	}
}
