// Package accounts lists the claude accounts in docket's rotation and lets the
// user make one of them the default. It holds no service and runs no commands,
// so its Update is testable with synthetic key messages.
package accounts

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/haacked/docket/internal/core/account"
	"github.com/haacked/docket/internal/tui/format"
	"github.com/haacked/docket/internal/tui/msg"
)

type Styles struct {
	Row      lipgloss.Style
	Selected lipgloss.Style
	Dim      lipgloss.Style
	Err      lipgloss.Style
}

// Row is one account of the rotation, in rotation order. The first row is the
// default.
type Row struct {
	// Dir is the account's config dir, or "" for claude's default login.
	Dir string
	// Label is who the account is signed in as, or "" when docket cannot read
	// it.
	Label string
	// Until is when the account's usage limit resets, or zero when no limit is
	// in force.
	Until time.Time
	// Next is true for the account a new review runs under.
	Next bool
}

// Name is how the screen and the status line show the account. claude's own
// login is named "default", which reads like the default account. Its name
// therefore adds "claude's own login", as docket account use does.
func (r Row) Name() string {
	label := r.Label
	if r.Dir == "" {
		label = strings.TrimSuffix("claude's own login, "+r.Label, ", ")
	}
	return account.Describe(r.Dir, label)
}

type Model struct {
	Rows   []Row
	Cursor int
	// Loading is true until the root answers with the rotation.
	Loading bool
	// Err is why the root could not read the rotation.
	Err error
	// Busy is true from the enter that makes an account the default until the
	// root answers.
	Busy    bool
	Spinner format.Spinner
	Styles  Styles
	Width   int
	// Height is the rows the list may use. Zero draws every row.
	Height int
}

func New(styles Styles) Model { return Model{Styles: styles} }

// Load starts the screen over while the root reads the rotation.
func (m Model) Load() Model {
	m.Rows, m.Cursor, m.Loading, m.Err, m.Busy = nil, 0, true, nil, false
	return m
}

// SetRotation shows the rotation the root read, or why it could not read it.
func (m Model) SetRotation(rows []Row, err error) Model {
	m.Rows, m.Loading, m.Err = rows, false, err
	m.Cursor = min(m.Cursor, max(0, len(m.Rows)-1))
	return m
}

func (m Model) Update(message tea.Msg) (Model, tea.Cmd) {
	key, ok := message.(tea.KeyPressMsg)
	if !ok {
		return m, nil
	}
	switch key.String() {
	case "j", "down":
		if m.Cursor < len(m.Rows)-1 {
			m.Cursor++
		}
	case "k", "up":
		if m.Cursor > 0 {
			m.Cursor--
		}
	case "g", "home":
		m.Cursor = 0
	case "G", "end":
		m.Cursor = max(0, len(m.Rows)-1)
	case "enter":
		if m.Busy || m.Cursor >= len(m.Rows) {
			return m, nil
		}
		m.Busy = true
		return m, msg.Send(msg.UseAccount{Dir: m.Rows[m.Cursor].Dir})
	case "esc":
		return m, msg.Send(msg.Goto{Screen: msg.Dashboard})
	case "?":
		return m, msg.Send(msg.OpenHelp{})
	}
	return m, nil
}

func (m Model) View() string {
	if m.Loading {
		return m.Spinner.Render("Reading the claude accounts")
	}
	width := format.Width(m.Width)
	var lines []string
	if m.Err != nil {
		lines = append(lines, m.Styles.Err.Render(format.Truncate("  "+format.OneLine(m.Err), width)), "")
	}
	cursorLine := 0
	for i, r := range m.Rows {
		if i == m.Cursor {
			cursorLine = len(lines)
		}
		lines = append(lines, m.row(i, r, i == m.Cursor, width))
	}
	return format.Pane(m.header(), lines, cursorLine, m.Height)
}

// header says what the order means, because an account over its usage limit
// stays first while the next review runs under another. It cuts that text
// rather than the work in flight, so the spinner stays in view on a narrow
// terminal.
func (m Model) header() string {
	var work string
	if m.Busy {
		work = m.Styles.Dim.Render(" · ") + m.Spinner.Render("saving")
	}
	text := format.Truncate("New reviews run under the first account that is under its usage limits", format.Width(m.Width)-format.Columns(work))
	return m.Styles.Dim.Render(text) + work
}

func (m Model) row(i int, r Row, selected bool, width int) string {
	cursor, style := "  ", m.Styles.Row
	if selected {
		cursor, style = "> ", m.Styles.Selected
	}
	var notes []string
	if i == 0 {
		notes = append(notes, "default")
	}
	if r.Next {
		notes = append(notes, "next review")
	}
	if !r.Until.IsZero() {
		notes = append(notes, "over its usage limit until "+account.When(r.Until))
	}
	left, fitted := format.Row(fmt.Sprintf("%s%d. ", cursor, i+1), r.Name(), strings.Join(notes, " · "), width)
	if fitted == "" {
		return style.Render(left)
	}
	return style.Render(left) + " " + m.Styles.Dim.Render(fitted)
}
