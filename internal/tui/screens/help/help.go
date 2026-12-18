// Package help shows the full key reference across every screen. Like every
// screen it holds no service and runs no commands, so its Update is testable
// with synthetic key messages.
package help

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/haacked/docket/internal/tui/msg"
)

type Styles struct {
	Group lipgloss.Style
	Label lipgloss.Style
}

// Entry is one key, shared by the footer (keymap.go's helpFor) and the full
// help screen (View, below), so the two cannot drift the way they did
// before this table existed. Short is the footer label, and an empty Short
// leaves the key out of the footer. Dashboard uses that for its movement
// keys, which have no room there. It also uses that for its archived
// toggle, whose label depends on state and is built by helpFor instead.
type Entry struct {
	Key   string
	Short string
	Long  string
}

// Dashboard, NewReview, Submit, Notes, Requests, Teams, and Accounts are the
// per-screen key tables.
// NewReview and Submit have no entry for ?. Each holds a free-text field, so
// neither binds it.
var (
	Dashboard = []Entry{
		{Key: "n", Short: "new", Long: "start a new review"},
		{Key: "i", Short: "requests", Long: "list the pull requests waiting on your review"},
		{Key: "c", Short: "account", Long: "choose the claude account new reviews run under"},
		{Key: "enter", Short: "open", Long: "open the review session, or a session about the notes when there is none"},
		{Key: "s", Short: "submit", Long: "submit your pending review"},
		{Key: "v", Short: "notes", Long: "view the review notes"},
		{Key: "o", Short: "github", Long: "open the pull request on GitHub, at your review when it is a draft"},
		{Key: "u", Short: "re-review", Long: "review again, appending to or overwriting the review"},
		{Key: "x", Short: "abandon", Long: "abandon the selected record"},
		{Key: "r", Short: "refresh", Long: "refresh the selected record from GitHub"},
		{Key: "R", Short: "refresh all", Long: "refresh every record from GitHub"},
		{Key: "a", Long: "show or hide archived records"},
		{Key: "j/k ↓/↑", Long: "move the selection"},
		{Key: "g/G", Long: "jump to the top or bottom"},
		{Key: "?", Short: "help", Long: "toggle this help"},
		{Key: "q", Short: "quit", Long: "quit"},
	}
	NewReview = []Entry{
		{Key: "enter", Short: "start", Long: "start the review"},
		{Key: "tab", Short: "engine", Long: "change the engine"},
		{Key: "ctrl+b", Short: "background", Long: "toggle background vs. this terminal"},
		{Key: "v/a/o", Long: "when a review exists: open, append, or overwrite"},
		{Key: "esc", Short: "back", Long: "back to the dashboard"},
	}
	Submit = []Entry{
		{Key: "ctrl+s", Short: "submit", Long: "submit"},
		{Key: "tab", Short: "event", Long: "change the event"},
		{Key: "esc", Short: "back", Long: "back to the dashboard"},
	}
	Notes = []Entry{
		{Key: "e", Short: "edit", Long: "edit in $EDITOR"},
		{Key: "o", Short: "github", Long: "open the review on GitHub"},
		{Key: "↑/↓", Short: "scroll", Long: "scroll"},
		{Key: "?", Short: "help", Long: "toggle this help"},
		{Key: "esc/q", Short: "back", Long: "back to the dashboard"},
	}
	Requests = []Entry{
		{Key: "space", Short: "mark", Long: "mark or unmark the selected pull request"},
		{Key: "enter", Short: "start", Long: "start the marked pull requests as background reviews, or open the selected pull request, or its review when one is already open"},
		{Key: "y/n", Long: "when starting marked pull requests you are not assigned to: assign yourself on GitHub, or not"},
		{Key: "a/o/s", Long: "when marked pull requests already have a review of yours: append, overwrite, or skip them"},
		{Key: "o", Short: "github", Long: "open the selected pull request on GitHub, at your review when it is a draft"},
		{Key: "r", Short: "refresh", Long: "search GitHub again"},
		{Key: "t", Short: "teams", Long: "choose the teams whose review requests this screen lists"},
		{Key: "d", Long: "show or hide draft pull requests"},
		{Key: "c", Long: "show or hide the pull requests a teammate has taken"},
		{Key: "p", Long: "show or hide the pull requests that changed since your review and did not ask you again"},
		{Key: "j/k ↓/↑", Long: "move the selection"},
		{Key: "g/G", Long: "jump to the top or bottom"},
		{Key: "?", Short: "help", Long: "toggle this help"},
		{Key: "esc", Short: "back", Long: "back to the dashboard"},
	}
	Teams = []Entry{
		{Key: "space", Short: "check", Long: "check or uncheck the selected team"},
		{Key: "enter", Short: "save", Long: "save the checked teams and search GitHub again"},
		{Key: "j/k ↓/↑", Long: "move the selection"},
		{Key: "g/G", Long: "jump to the top or bottom"},
		{Key: "?", Short: "help", Long: "toggle this help"},
		{Key: "esc", Short: "back", Long: "back to the review requests without saving"},
	}
	Accounts = []Entry{
		{Key: "enter", Short: "make default", Long: "make the selected account the default, saved to config.toml"},
		{Key: "j/k ↓/↑", Long: "move the selection"},
		{Key: "g/G", Long: "jump to the top or bottom"},
		{Key: "?", Short: "help", Long: "toggle this help"},
		{Key: "esc", Short: "back", Long: "back to the dashboard without saving"},
	}
	everywhere = []Entry{Quit}
)

// Quit is ctrl+c, which every screen honors. helpFor ends each screen's footer
// with it, and the help screen lists it under Everywhere.
var Quit = Entry{Key: "ctrl+c", Short: "quit", Long: "quit"}

// Footer returns the entries the footer shows, in table order, skipping any
// entry whose Short is empty.
func Footer(entries []Entry) []Entry {
	var out []Entry
	for _, e := range entries {
		if e.Short != "" {
			out = append(out, e)
		}
	}
	return out
}

type Model struct {
	// Return is the screen that was showing before help opened. Esc and ?
	// close back to it.
	Return   msg.Screen
	Viewport viewport.Model
	Styles   Styles
}

// New builds the pane and sets its content immediately, rather than on every
// View. The reference text depends only on Styles, fixed for the Model's
// life, so there is nothing later that would need to change it. Setting it
// once here, rather than from View, is also what makes Update's scrolling
// work. Update persists the Viewport it returns. A View that set content on
// its own value-receiver copy would never reach that persisted one.
func New(styles Styles) Model {
	m := Model{Styles: styles, Viewport: viewport.New()}
	m.Viewport.SetContent(content(styles))
	return m
}

// For records the screen to return to when help closes.
func (m Model) For(from msg.Screen) Model {
	m.Return = from
	return m
}

// SetSize refits the pane. The reference text is long enough to overflow an
// ordinary terminal on its own. The viewport is what makes the rest of it
// reachable by scrolling, instead of silently cut off.
func (m Model) SetSize(width, height int) Model {
	m.Viewport.SetWidth(width)
	m.Viewport.SetHeight(max(height, 1))
	// A taller pane keeps its scroll offset, which can leave blank rows past the
	// last line.
	if m.Viewport.PastBottom() {
		m.Viewport.GotoBottom()
	}
	return m
}

// Update closes on esc or ? and hands every other key to the viewport. The
// viewport only reacts to its own scroll keys and leaves the rest as a
// no-op, which keeps a key the screen underneath would act on, such as n
// for a new review, from leaking through while help is on top.
func (m Model) Update(message tea.Msg) (Model, tea.Cmd) {
	if key, ok := message.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "esc", "?":
			return m, msg.Send(msg.Goto{Screen: m.Return})
		}
	}

	var cmd tea.Cmd
	m.Viewport, cmd = m.Viewport.Update(message)
	return m, cmd
}

func (m Model) View() string {
	return m.Viewport.View()
}

// content is the full reference text, built once by New and never changed
// afterward.
func content(styles Styles) string {
	var b strings.Builder
	section := func(title string, entries []Entry) {
		b.WriteString(styles.Group.Render(title) + "\n")
		for _, e := range entries {
			b.WriteString(keyLine(styles, e.Key, e.Long))
		}
		b.WriteString("\n")
	}

	section("Dashboard", Dashboard)
	section("New review", NewReview)
	section("Submit", Submit)
	section("Notes", Notes)
	section("Review requests", Requests)
	section("Teams", Teams)
	section("Claude accounts", Accounts)
	section("Everywhere", everywhere)

	return strings.TrimRight(b.String(), "\n")
}

// keyLine is one row: a key or chord, padded so the descriptions that follow
// it line up.
func keyLine(s Styles, key, desc string) string {
	return fmt.Sprintf("  %s %s\n", s.Label.Render(fmt.Sprintf("%-10s", key)), desc)
}
