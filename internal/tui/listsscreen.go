package tui

import (
	"context"
	"fmt"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/yippieskippie24/aps-tools/internal/clipboard"
	"github.com/yippieskippie24/aps-tools/internal/connectors"
	"github.com/yippieskippie24/aps-tools/internal/lists"
	"github.com/yippieskippie24/aps-tools/internal/progress"
)

// This file is the "Mailing lists" screen: every list (news@, photos@, …)
// on the left, and the highlighted list's members on the right, each with
// their name from the sheet and whether Cloudflare will deliver to them.
// Enter on a list opens what you can do with it (add or remove people,
// undo, delete); n makes a new list. → moves into the members, where
// enter opens what you can do for that person (their lists, a new
// address, taking them off every list). The planning and the changes
// themselves are in internal/lists; this file only draws and asks.
//
// Every change is shown as a plan first ("Make 2 changes?"), runs as a
// task, and is recorded in the activity log and the list history.

// listsView holds the Mailing lists screen's state.
type listsView struct {
	loading bool
	err     string
	ov      *lists.Overview
	stale   bool // a change was made elsewhere: read the lists again on opening
	cursor  int  // the highlighted list
	members bool // the members pane has the keys (→), not the lists
	mcursor int  // the highlighted member
	mtop    int  // first member shown
}

// listsDoneMsg carries freshly read lists (or why they couldn't be read).
type listsDoneMsg struct {
	ov  lists.Overview
	err error
}

// listPlanMsg carries a planned change, ready to confirm.
type listPlanMsg struct {
	plan   lists.Plan
	err    error
	member *memberView // set when it was planned from a member's popup
}

// listRunMsg carries a plan after it was run.
type listRunMsg struct {
	plan   lists.Plan
	err    error
	member *memberView
}

// memberListsMsg carries the lists, read so a member's tick boxes can be
// shown.
type memberListsMsg struct {
	ov  lists.Overview
	err error
	mv  memberView
}

// listCopiedMsg reports copying a list's addresses.
type listCopiedMsg struct {
	n   int
	err error
}

// openLists shows the screen, reading the lists the first time (or after
// a change made from a member's popup).
func (a App) openLists() (App, tea.Cmd) {
	a.screen = screenLists
	if (a.lists.ov == nil || a.lists.stale) && !a.lists.loading {
		return a.loadLists()
	}
	return a, nil
}

// loadLists reads the lists, Cloudflare's addresses and the sheet in the
// background. Read-only.
func (a App) loadLists() (App, tea.Cmd) {
	ctx, watch, ok := a.begin("Reading the mailing lists")
	if !ok {
		return a, nil
	}
	a.lists.loading, a.lists.err = true, ""
	return a, tea.Batch(watch, func() tea.Msg {
		_, conns, err := a.connect(ctx)
		if err != nil {
			return listsDoneMsg{err: err}
		}
		ov, err := lists.Load(ctx, conns)
		return listsDoneMsg{ov: ov, err: err}
	})
}

// listsMsg handles this screen's background results.
func (a App) listsMsg(msg tea.Msg) (App, tea.Cmd) {
	switch msg := msg.(type) {
	case listsDoneMsg:
		lv := &a.lists
		lv.loading = false
		if msg.err != nil {
			lv.err = msg.err.Error()
			return a, nil
		}
		lv.ov, lv.err, lv.stale = &msg.ov, "", false
		lv.clamp()
	case memberListsMsg:
		if msg.err != nil {
			a.flash = "Couldn't read the mailing lists: " + msg.err.Error()
			return a, nil
		}
		a.lists.ov, a.lists.stale = &msg.ov, false
		a.lists.clamp()
		return a.openPopup(a.memberListsPopup(msg.ov, msg.mv))
	case listPlanMsg:
		if msg.err != nil {
			a.flash = "✗ " + msg.err.Error()
			return a, nil
		}
		return a.openPopup(a.listPlanPopup(msg.plan, msg.member))
	case listRunMsg:
		a.pop = nil
		if msg.err != nil {
			a.flash = "✗ " + msg.plan.Summary() + ": see the popup."
		} else {
			a.flash = "✓ " + msg.plan.Title + ": " + msg.plan.Summary() + "."
		}
		a, _ = a.openPopup(a.listDonePopup(msg.plan))
		// Show what's true now: read the lists again on this screen, or
		// check the member again on theirs.
		a.lists.stale = true
		if msg.member != nil && a.screen != screenLists {
			return a.recheckAs(msg.member.person, true)
		}
		if a.screen == screenLists {
			return a.loadLists()
		}
	case listCopiedMsg:
		if msg.err != nil {
			a.flash = "Couldn't copy: " + msg.err.Error()
		} else {
			a.flash = fmt.Sprintf("✓ Copied %s: paste them into Bcc.", countOf(msg.n, "address", "addresses"))
		}
	}
	return a, nil
}

// clamp keeps both cursors on a row after the lists change.
func (lv *listsView) clamp() {
	n := 0
	if lv.ov != nil {
		n = len(lv.ov.Lists)
	}
	lv.cursor = min(max(lv.cursor, 0), max(n-1, 0))
	rows := 0
	if l, ok := lv.selected(); ok {
		rows = len(l.Rows)
	}
	lv.mcursor = min(max(lv.mcursor, 0), max(rows-1, 0))
	if rows == 0 {
		lv.members = false
	}
}

// selected is the highlighted list, if any.
func (lv listsView) selected() (lists.List, bool) {
	if lv.ov == nil || lv.cursor >= len(lv.ov.Lists) {
		return lists.List{}, false
	}
	return lv.ov.Lists[lv.cursor], true
}

func (a App) updateLists(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	lv := &a.lists
	key := msg.String()
	if key == "q" || (key == "esc" && !lv.members) {
		a.screen = screenHome
		return a, nil
	}
	if lv.loading {
		return a, nil
	}
	if key == "r" {
		return a.loadLists()
	}
	if lv.ov == nil {
		return a, nil
	}
	l, haveList := lv.selected()
	switch key {
	case "n":
		return a.openPopup(a.newListPopup())
	case "?":
		a.screen = screenHelp
	case "right", "l", "tab":
		if haveList && len(l.Rows) > 0 {
			lv.members = true
		}
	case "left", "h", "shift+tab", "esc":
		lv.members = false
	case "up", "k":
		if lv.members {
			lv.mcursor--
		} else {
			lv.cursor = (lv.cursor - 1 + len(lv.ov.Lists)) % max(len(lv.ov.Lists), 1)
			lv.mcursor, lv.mtop = 0, 0
		}
	case "down", "j":
		if lv.members {
			lv.mcursor++
		} else {
			lv.cursor = (lv.cursor + 1) % max(len(lv.ov.Lists), 1)
			lv.mcursor, lv.mtop = 0, 0
		}
	case "pgdown", "space":
		if lv.members {
			lv.mcursor += a.listMembersHeight()
		}
	case "pgup":
		if lv.members {
			lv.mcursor -= a.listMembersHeight()
		}
	case "enter":
		if !haveList {
			return a, nil
		}
		if lv.members && lv.mcursor < len(l.Rows) {
			m := l.Rows[lv.mcursor]
			return a.openPopup(a.listMemberPopup(l, m))
		}
		return a.openPopup(a.listActionsPopup(l))
	}
	lv.clamp()
	h := a.listMembersHeight()
	if lv.mcursor < lv.mtop {
		lv.mtop = lv.mcursor
	}
	if lv.mcursor >= lv.mtop+h {
		lv.mtop = lv.mcursor - h + 1
	}
	return a, nil
}

func (a App) listsKeys() string {
	lv := a.lists
	switch {
	case lv.loading || lv.ov == nil:
		return a.keyHelp("r", "read again", "esc", "back")
	case lv.members:
		return a.keyHelp("↑/↓", "member", "enter", "what you can do for them", "←", "back to the lists", "r", "read again")
	}
	return a.keyHelp("↑/↓", "list", "enter", "what you can do", "→", "its members", "n", "new list", "r", "read again", "esc", "back")
}

// listsHeader is how many lines come above the panes.
func (a App) listsHeader() int {
	n := 3 // heading, the "checked" line, a blank line
	if a.lists.ov != nil && a.lists.ov.SheetProblem != "" {
		n++
	}
	return n
}

// listMembersHeight is how many members fit in the right-hand pane, under
// the list's own details (4 lines).
func (a App) listMembersHeight() int {
	return max(a.cardInnerHeight()-a.listsHeader()-6, 3)
}

func (a App) viewLists(w int) string {
	s := a.styles
	lv := a.lists
	inner := innerWidth(w)
	var b strings.Builder
	b.WriteString(s.heading.Render("Mailing lists") + "\n")
	switch {
	case lv.loading:
		spinner := lipgloss.NewStyle().Foreground(s.p.accent).Render(spinnerFrames[a.spin])
		b.WriteString(spinner + " " + s.subtle.Render("Reading the mailing lists from Cloudflare… (read-only)"))
		return b.String()
	case lv.err != "":
		b.WriteString(lipgloss.NewStyle().Foreground(s.p.fail).Width(inner).Render(lv.err))
		b.WriteString("\n\n" + s.subtle.Render("Press r to try again."))
		return b.String()
	case lv.ov == nil:
		return b.String()
	}
	ov := *lv.ov
	b.WriteString(s.subtle.Render(fitWidth(fmt.Sprintf("%s on %s · read %s · r to read again", countOf(len(ov.Lists), "list", "lists"), ov.Domain, ago(ov.CheckedAt)), inner)) + "\n")
	if ov.SheetProblem != "" {
		b.WriteString(lipgloss.NewStyle().Foreground(s.p.warn).Render(fitWidth("! Names aren't shown: "+ov.SheetProblem, inner)) + "\n")
	}
	b.WriteString("\n")

	leftW := min(max(inner/3, 26), 36)
	rightW := max(inner-leftW-3, 20)
	h := a.cardInnerHeight() - a.listsHeader() - 1
	head := lipgloss.NewStyle().Foreground(s.p.subtle).Bold(true)
	nameW := leftW - 2 - 10
	left := []string{"  " + head.Width(nameW).Render("List") + head.Width(5).Align(lipgloss.Right).Render("On") + head.Width(5).Align(lipgloss.Right).Render("!")}
	if len(ov.Lists) == 0 {
		left = append(left, s.subtle.Render("  No lists yet: n makes one."))
	}
	for i, l := range ov.Lists {
		sel := i == lv.cursor
		bg, marker := lipgloss.NewStyle(), "  "
		if sel {
			bg, marker = bg.Background(s.p.selected), "▸ "
			if lv.members {
				bg = bg.Background(s.p.faint)
			}
		}
		warn := ""
		if l.Unverified > 0 {
			warn = fmt.Sprint(l.Unverified)
		}
		if l.Problem() != "" {
			warn = "?"
		}
		name := fitWidth(l.Name+"@", nameW-1)
		tag := ""
		if l.AllMembers && lipgloss.Width(name)+5 <= nameW {
			tag = " all"
		}
		left = append(left, bg.Foreground(s.p.accent).Bold(true).Render(marker)+
			s.text.Inherit(bg).Render(name)+lipgloss.NewStyle().Foreground(s.p.accent).Inherit(bg).Width(nameW-lipgloss.Width(name)).Render(tag)+
			s.text.Inherit(bg).Width(5).Align(lipgloss.Right).Render(fmt.Sprint(len(l.Members)))+
			lipgloss.NewStyle().Foreground(s.p.warn).Bold(true).Inherit(bg).Width(5).Align(lipgloss.Right).Render(warn))
	}
	left = append(left, "", s.subtle.Render(fitWidth("  all: the all-members list", leftW)), s.subtle.Render(fitWidth("  !: won't get mail yet", leftW)))
	right := ""
	if l, ok := lv.selected(); ok {
		right = a.viewListDetails(l, ov, rightW)
	}
	b.WriteString(a.splitPanes(strings.Join(left, "\n"), right, leftW, rightW, h))
	return strings.TrimRight(b.String(), "\n")
}

// viewListDetails is the right-hand pane: the list, then its members.
func (a App) viewListDetails(l lists.List, ov lists.Overview, width int) string {
	s := a.styles
	lv := a.lists
	var lines []string
	lines = append(lines, s.text.Bold(true).Render(fitWidth(l.Address, width)))
	facts := []string{s.text.Render(countOf(len(l.Members), "member", "members"))}
	if l.Unverified > 0 {
		facts = append(facts, lipgloss.NewStyle().Foreground(s.p.warn).Render(fmt.Sprintf("%d won't get mail", l.Unverified)))
	}
	if l.NotOnSheet > 0 && ov.SheetProblem == "" {
		facts = append(facts, s.text.Render(fmt.Sprintf("%d not on the sheet", l.NotOnSheet)))
	}
	lines = append(lines, ansi.Truncate(strings.Join(facts, s.subtle.Render(" · ")), width, "…"))
	if p := l.Problem(); p != "" {
		lines = append(lines, lipgloss.NewStyle().Foreground(s.p.fail).Render(fitWidth("! "+p, width)))
	} else {
		lines = append(lines, s.subtle.Render(fitWidth(fmt.Sprintf("%s on %q · %d of about 5,000 characters", l.Variable, l.Worker, l.Size), width)))
	}
	lines = append(lines, "")
	if len(l.Rows) == 0 {
		lines = append(lines, s.subtle.Render("Nobody is on it yet. Enter → Add people."))
		return strings.Join(lines, "\n")
	}
	h := a.listMembersHeight()
	top := lv.mtop
	if !lv.members {
		top = 0
	}
	end := min(top+h, len(l.Rows))
	for i := top; i < end; i++ {
		lines = append(lines, a.listMemberRow(l.Rows[i], ov, width, lv.members && i == lv.mcursor))
	}
	if len(l.Rows) > h {
		more := fmt.Sprintf("%d–%d of %d", top+1, end, len(l.Rows))
		if !lv.members {
			more += " · → to see them all"
		}
		lines = append(lines, s.subtle.Render(more))
	}
	return strings.Join(lines, "\n")
}

// listMemberRow is one member: whether mail reaches them, then their name
// and address.
func (a App) listMemberRow(m lists.Member, ov lists.Overview, width int, selected bool) string {
	s := a.styles
	bg, marker := lipgloss.NewStyle(), "  "
	if selected {
		bg, marker = bg.Background(s.p.selected), "▸ "
	}
	icon := map[lists.Status]connectors.State{lists.Verified: connectors.StateOK, lists.Unverified: connectors.StatePending, lists.NotAdded: connectors.StateMissing}[m.Status]
	row := bg.Foreground(s.p.accent).Bold(true).Render(marker) + a.stateColor(icon).Inherit(bg).Render(iconFor(m.Status)+" ")
	room := width - 4
	if m.Name != "" {
		name := fitWidth(m.Name, room)
		row += s.text.Inherit(bg).Render(name)
		if left := room - lipgloss.Width(name) - 2; left > 8 {
			row += s.subtle.Inherit(bg).Render("  " + fitWidth(m.Email, left))
		}
	} else {
		email := fitWidth(m.Email, room)
		row += s.text.Inherit(bg).Render(email)
		if left := room - lipgloss.Width(email) - 2; left > 12 && ov.SheetProblem == "" {
			row += lipgloss.NewStyle().Foreground(s.p.warn).Inherit(bg).Render("  " + fitWidth("not on the sheet", left))
		}
	}
	return row
}

// iconFor is a member's mail icon: ✓ verified, … waiting, ✗ no mail.
func iconFor(st lists.Status) string {
	switch st {
	case lists.Verified:
		return "✓"
	case lists.Unverified:
		return "…"
	}
	return "✗"
}

// ---- Popups ----

// listActionsPopup is what Enter opens on a list.
func (a App) listActionsPopup(l lists.List) *popup {
	ov := *a.lists.ov
	sub := countOf(len(l.Members), "member", "members")
	if l.Unverified > 0 {
		sub += fmt.Sprintf(" · %d won't get mail yet", l.Unverified)
	}
	pop := &popup{title: l.Address, sub: sub}
	problem := l.Problem()
	add := popItem{label: "Add people…", suggested: true, run: func(a App) (App, tea.Cmd) { return a.openPopup(a.addPeoplePopup(l)) }}
	remove := popItem{label: "Remove people…", run: func(a App) (App, tea.Cmd) {
		return a.openPopup(a.removePeoplePopup(l, l.Rows, "Remove people from "+l.Address))
	}}
	if len(l.Rows) == 0 {
		remove.off = "nobody on it"
	}
	off := l.OffSheet()
	tidy := popItem{label: fmt.Sprintf("Review people not on the sheet (%d)…", len(off)), run: func(a App) (App, tea.Cmd) {
		return a.openPopup(a.removePeoplePopup(l, off, "On "+l.Address+" but not on the membership sheet"))
	}}
	switch {
	case ov.SheetProblem != "":
		tidy.off = "the sheet couldn't be read"
	case len(off) == 0:
		tidy.label, tidy.off = "Review people not on the sheet…", "none"
	}
	undo := popItem{label: "Undo the last change…", run: func(a App) (App, tea.Cmd) {
		return a.planLists("Planning the undo for "+l.Address, nil, func(ctx context.Context, svc lists.Service, hist *lists.History) (lists.Plan, error) {
			return lists.PlanUndo(ctx, svc, hist, l.Address)
		})
	}}
	if last, ok := a.lastListChange(l.Address); !ok {
		undo.off = "nothing to undo yet"
	} else {
		undo.label = "Undo the last change (" + fitWidth(last.What, 48) + ")…"
	}
	copyAll := popItem{label: "Copy the addresses (to paste into Bcc)", run: func(a App) (App, tea.Cmd) {
		emails := l.Emails()
		return a, func() tea.Msg { return listCopiedMsg{n: len(emails), err: clipboard.Copy(strings.Join(emails, ", "))} }
	}}
	if len(l.Members) == 0 {
		copyAll.off = "nobody on it"
	}
	del := popItem{label: "Delete this list…", run: func(a App) (App, tea.Cmd) {
		return a.planLists("Planning to delete "+l.Address, nil, func(ctx context.Context, svc lists.Service, _ *lists.History) (lists.Plan, error) {
			return lists.PlanDelete(ctx, svc, l.Name)
		})
	}}
	if l.AllMembers {
		del.off = "it's the all-members list"
	}
	if problem != "" {
		pop.lines = []string{lipgloss.NewStyle().Foreground(a.styles.p.fail).Render("! " + problem + ", so it can't be changed here.")}
		add.off, remove.off, tidy.off, undo.off = "can't change it", "can't change it", "can't change it", "can't change it"
	}
	pop.items = []popItem{add, remove, tidy, undo, copyAll, del}
	return pop
}

// lastListChange is the latest recorded change to a list, if any.
func (a App) lastListChange(address string) (lists.Change, bool) {
	h, err := a.listHistory()
	if err != nil {
		return lists.Change{}, false
	}
	c, ok, err := h.Last(address)
	return c, ok && err == nil
}

// listHistory is the list history next to the activity log.
func (a App) listHistory() (*lists.History, error) {
	log, err := a.activityLog()
	if err != nil {
		return nil, err
	}
	return lists.HistoryNextTo(log.Path()), nil
}

// addPeoplePopup offers everyone on the sheet who isn't on the list, as
// tick boxes, and typing or pasting addresses instead.
func (a App) addPeoplePopup(l lists.List) *popup {
	ov := *a.lists.ov
	pop := &popup{title: "Add people to " + l.Address, sub: "Tick people from the membership sheet, or type addresses instead.", allowNone: true}
	for _, p := range ov.NotOn(l) {
		label := p.Person.Name()
		if label == "" {
			label = p.Person.Email
		}
		detail := p.Person.Email
		if p.Status.State != connectors.StateOK {
			detail += " · " + p.Status.Summary
		}
		pop.checks = append(pop.checks, checkRow{label: label, detail: detail, key: p.Person.Email})
	}
	paste := popItem{label: "Type or paste addresses instead…", run: func(a App) (App, tea.Cmd) { return a.openPopup(a.pastePopup(l)) }}
	pop.refresh = func(p *popup) {
		n := len(p.ticked())
		add := popItem{label: fmt.Sprintf("Add %s to %s", countOf(n, "person", "people"), l.Address), suggested: true, run: func(a App) (App, tea.Cmd) {
			emails := p.ticked()
			return a.planLists("Planning the change to "+l.Address, nil, func(ctx context.Context, svc lists.Service, _ *lists.History) (lists.Plan, error) {
				return lists.PlanMembers(ctx, svc, l.Name, emails, nil)
			})
		}}
		if n == 0 {
			add.label, add.off = "Add people to "+l.Address, "tick someone first"
		}
		p.items = []popItem{add, paste}
	}
	if len(pop.checks) == 0 {
		pop.lines = []string{a.styles.subtle.Render("Everyone on the sheet is already on it (or the sheet couldn't be read).")}
	}
	return pop
}

// pastePopup takes addresses typed or pasted in any form.
func (a App) pastePopup(l lists.List) *popup {
	in := a.newInput("alex@example.com, sam@example.com", 5000)
	return &popup{
		title: "Add people to " + l.Address,
		lines: []string{a.styles.subtle.Render("Type or paste addresses (⌘V), separated by commas or spaces. Copied from Mail with names is fine.")},
		input: &in,
		onInput: func(a App, value string) (App, tea.Cmd) {
			good, bad := lists.ParseAddresses(value)
			switch {
			case len(bad) > 0:
				a.pop.inputErr = "These aren't email addresses: " + strings.Join(bad, ", ")
				return a, nil
			case len(good) == 0:
				a.pop.inputErr = "Type at least one email address."
				return a, nil
			}
			a.pop = nil
			return a.planLists("Planning the change to "+l.Address, nil, func(ctx context.Context, svc lists.Service, _ *lists.History) (lists.Plan, error) {
				return lists.PlanMembers(ctx, svc, l.Name, good, nil)
			})
		},
		footerHint: "enter see the change first · esc back",
	}
}

// removePeoplePopup offers rows as tick boxes (none ticked), to take off
// the list.
func (a App) removePeoplePopup(l lists.List, rows []lists.Member, title string) *popup {
	pop := &popup{title: title, sub: "Tick who to take off. Nothing changes until you've seen the plan."}
	if strings.Contains(title, "not on the sheet") {
		pop.lines = []string{a.styles.subtle.Render("They may be former members, or have a different address on the sheet. Role lists (like treasurer@) can rightly include people who aren't members.")}
	}
	for _, m := range rows {
		label := m.Name
		if label == "" {
			label = m.Email
		}
		detail := m.Email
		if m.Name == "" {
			detail = ""
		}
		if m.Status != lists.Verified {
			detail = strings.TrimPrefix(detail+" · "+m.Status.String(), " · ")
		}
		pop.checks = append(pop.checks, checkRow{label: label, detail: detail, key: m.Email})
	}
	pop.refresh = func(p *popup) {
		n := len(p.ticked())
		rm := popItem{label: fmt.Sprintf("Remove %s from %s", countOf(n, "person", "people"), l.Address), suggested: true, run: func(a App) (App, tea.Cmd) {
			emails := p.ticked()
			return a.planLists("Planning the change to "+l.Address, nil, func(ctx context.Context, svc lists.Service, _ *lists.History) (lists.Plan, error) {
				return lists.PlanMembers(ctx, svc, l.Name, nil, emails)
			})
		}}
		if n == 0 {
			rm.label, rm.off = "Remove people from "+l.Address, "tick someone first"
		}
		p.items = []popItem{rm}
	}
	return pop
}

// newListPopup asks for a new list's name.
func (a App) newListPopup() *popup {
	domain := ""
	if a.lists.ov != nil {
		domain = a.lists.ov.Domain
	}
	in := a.newInput("e.g. photo-walks", 64)
	return &popup{
		title: "Make a new mailing list",
		lines: []string{a.styles.subtle.Render("Type the part before the @ (letters, digits, dots and dashes). It's made empty: add people next. The tool needs Email Routing Rules: Edit on its Cloudflare token for this.")},
		sub:   "Its address will be name@" + domain,
		input: &in,
		onInput: func(a App, value string) (App, tea.Cmd) {
			name := strings.TrimSpace(value)
			if name == "" {
				a.pop.inputErr = "Type a name for the list."
				return a, nil
			}
			a.pop = nil
			return a.planLists("Planning the new list", nil, func(ctx context.Context, svc lists.Service, _ *lists.History) (lists.Plan, error) {
				return lists.PlanCreate(ctx, svc, name, nil)
			})
		},
		footerHint: "enter see the plan first · esc back",
	}
}

// listMemberItems is what can be done about one person's lists: shared by
// the member popup (Members, Check a member) and a list's members here.
func (a App) listMemberItems(mv memberView) []popItem {
	email := mv.person.Email
	return []popItem{
		{label: "Mailing lists…", run: func(a App) (App, tea.Cmd) { return a.loadMemberLists(mv) }},
		{label: "Change their email address on every list…", run: func(a App) (App, tea.Cmd) { return a.openPopup(a.addressPopup(mv)) }},
		{label: "They've left APS: take them off every list…", run: func(a App) (App, tea.Cmd) { return a.openPopup(a.offboardPopup(mv)) }},
		{label: "Their activity log", run: func(a App) (App, tea.Cmd) {
			a = a.openLog()
			a.log.filter.SetValue(email)
			return a, nil
		}},
	}
}

// listMemberPopup is what Enter opens on a member of a list.
func (a App) listMemberPopup(l lists.List, m lists.Member) *popup {
	mv := memberView{person: connectors.Person{Email: m.Email}}
	if p := a.personFromSheet(m.Email); p != nil {
		mv.person = *p
	}
	rm := popItem{label: "Remove them from " + l.Address, run: func(a App) (App, tea.Cmd) {
		return a.planLists("Planning the change to "+l.Address, nil, func(ctx context.Context, svc lists.Service, _ *lists.History) (lists.Plan, error) {
			return lists.PlanMembers(ctx, svc, l.Name, nil, []string{m.Email})
		})
	}}
	sub := m.Email + " · " + m.Status.String()
	if !m.OnSheet && a.lists.ov != nil && a.lists.ov.SheetProblem == "" {
		sub += " · not on the sheet"
	}
	items := append([]popItem{rm}, a.listMemberItems(mv)...)
	items[1].suggested = true
	return &popup{title: m.Who(), sub: sub, items: items}
}

// personFromSheet finds someone on the sheet by email, from the lists'
// copy of it.
func (a App) personFromSheet(email string) *connectors.Person {
	if a.lists.ov == nil {
		return nil
	}
	for _, p := range a.lists.ov.People {
		if strings.EqualFold(p.Person.Email, email) {
			person := p.Person
			return &person
		}
	}
	return nil
}

// loadMemberLists reads the lists, then shows mv's tick boxes.
func (a App) loadMemberLists(mv memberView) (App, tea.Cmd) {
	ctx, watch, ok := a.begin("Reading the mailing lists")
	if !ok {
		return a, nil
	}
	return a, tea.Batch(watch, func() tea.Msg {
		_, conns, err := a.connect(ctx)
		if err != nil {
			return memberListsMsg{err: err, mv: mv}
		}
		ov, err := lists.Load(ctx, conns)
		return memberListsMsg{ov: ov, err: err, mv: mv}
	})
}

// memberListsPopup shows every list as a tick box, ticked for the lists
// mv is on, so they can be changed all at once.
func (a App) memberListsPopup(ov lists.Overview, mv memberView) *popup {
	email := mv.person.Email
	pop := &popup{title: "Mailing lists for " + mv.name(), sub: email, allowNone: true,
		footerHint: "space tick or untick · ↓ to the changes · enter continue · esc back"}
	on := map[string]bool{}
	for _, l := range ov.Lists {
		detail := countOf(len(l.Members), "member", "members")
		if l.AllMembers {
			detail += " · all members"
		}
		if p := l.Problem(); p != "" {
			detail = "can't be changed here: " + p
		}
		on[l.Address] = l.Has(email)
		pop.checks = append(pop.checks, checkRow{label: l.Address, detail: detail, key: l.Address, on: l.Has(email)})
	}
	if st, ok := ov.Destinations[strings.ToLower(email)]; !ok || st != lists.Verified {
		status := lists.NotAdded
		if ok {
			status = st
		}
		pop.lines = []string{lipgloss.NewStyle().Foreground(a.styles.p.warn).Render("Their address: " + status.String() + ", so list mail doesn't reach them yet.")}
	}
	pop.refresh = func(p *popup) {
		adds, removes := 0, 0
		for _, c := range p.checks {
			switch {
			case c.on && !on[c.key]:
				adds++
			case !c.on && on[c.key]:
				removes++
			}
		}
		save := popItem{label: changesLabel(adds, removes), suggested: true, run: func(a App) (App, tea.Cmd) {
			want := p.ticked()
			return a.planLists("Planning the changes for "+mv.name(), &mv, func(ctx context.Context, svc lists.Service, _ *lists.History) (lists.Plan, error) {
				return lists.PlanMemberLists(ctx, svc, email, want)
			})
		}}
		if adds+removes == 0 {
			save.label, save.off = "Save the changes", "nothing changed yet"
		}
		p.items = []popItem{save}
	}
	if len(pop.checks) == 0 {
		pop.lines = append(pop.lines, a.styles.subtle.Render("There are no mailing lists yet."))
	}
	return pop
}

// changesLabel is e.g. "Add to 1 list, take off 2".
func changesLabel(adds, removes int) string {
	var parts []string
	if adds > 0 {
		parts = append(parts, "add to "+countOf(adds, "list", "lists"))
	}
	if removes > 0 {
		parts = append(parts, "take off "+countOf(removes, "list", "lists"))
	}
	s := strings.Join(parts, ", ")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// addressPopup asks for a member's new address.
func (a App) addressPopup(mv memberView) *popup {
	in := a.newInput("their new address", 254)
	return &popup{
		title: "Change " + mv.name() + "'s email address",
		sub:   "Now: " + mv.person.Email,
		lines: []string{a.styles.subtle.Render("The new address replaces the old one on every list they're on, and Cloudflare emails it a verification link. The sheet is the membership chair's to update.")},
		input: &in,
		onInput: func(a App, value string) (App, tea.Cmd) {
			newEmail := strings.TrimSpace(value)
			if !strings.Contains(newEmail, "@") {
				a.pop.inputErr = "Type their new email address."
				return a, nil
			}
			a.pop = nil
			return a.planLists("Planning the address change", &mv, func(ctx context.Context, svc lists.Service, _ *lists.History) (lists.Plan, error) {
				return lists.PlanAddressChange(ctx, svc, mv.person.Email, newEmail)
			})
		},
		footerHint: "enter see the plan first · esc back",
	}
}

// offboardPopup asks how far to go for someone who has left.
func (a App) offboardPopup(mv memberView) *popup {
	plan := func(removeAddress bool) func(a App) (App, tea.Cmd) {
		return func(a App) (App, tea.Cmd) {
			return a.planLists("Planning the changes for "+mv.name(), &mv, func(ctx context.Context, svc lists.Service, _ *lists.History) (lists.Plan, error) {
				return lists.PlanOffboard(ctx, svc, mv.person.Email, removeAddress)
			})
		}
	}
	return &popup{
		title: mv.name() + " has left APS?",
		sub:   mv.person.Email,
		lines: []string{a.styles.subtle.Render("This takes them off every mailing list, so APS email stops reaching them. Their forum and help-desk accounts aren't changed. You'll see the plan first.")},
		items: []popItem{
			{label: "Take them off every list", suggested: true, run: plan(false)},
			{label: "…and remove their Cloudflare destination address too", run: plan(true)},
			{label: "Cancel", run: func(a App) (App, tea.Cmd) { return a, nil }},
		},
	}
}

// planLists plans a change in the background, then shows it to confirm.
// member is set when it's about one member (so they're checked again
// afterwards).
func (a App) planLists(label string, member *memberView, build func(ctx context.Context, svc lists.Service, hist *lists.History) (lists.Plan, error)) (App, tea.Cmd) {
	ctx, watch, ok := a.begin(label)
	if !ok {
		return a, nil
	}
	hist, histErr := a.listHistory()
	return a, tea.Batch(watch, func() tea.Msg {
		if histErr != nil {
			return listPlanMsg{err: histErr, member: member}
		}
		_, conns, err := a.connect(ctx)
		if err != nil {
			return listPlanMsg{err: err, member: member}
		}
		svc, err := lists.Find(conns)
		if err != nil {
			return listPlanMsg{err: err, member: member}
		}
		progress.Report(ctx, "Reading the mailing lists (nothing changes yet)")
		p, err := build(ctx, svc, hist)
		return listPlanMsg{plan: p, err: err, member: member}
	})
}

// listPlanPopup shows a plan and asks before making it.
func (a App) listPlanPopup(p lists.Plan, member *memberView) *popup {
	s := a.styles
	pop := &popup{title: p.Title}
	for _, st := range p.Steps {
		pop.lines = append(pop.lines, lipgloss.NewStyle().Foreground(s.p.accent).Bold(true).Render("→ ")+s.text.Render(st.Text))
	}
	if len(p.Steps) == 0 {
		pop.lines = append(pop.lines, lipgloss.NewStyle().Foreground(s.p.ok).Render("✓ Nothing to change."))
	}
	for _, n := range p.Notes {
		pop.lines = append(pop.lines, s.subtle.Render("· "+n))
	}
	if len(p.Steps) == 0 {
		pop.items = []popItem{{label: "Close", run: func(a App) (App, tea.Cmd) { return a, nil }}}
		return pop
	}
	pop.sub = "Nothing has changed yet. Each step checks Cloudflare again before it acts, and is recorded in the activity log."
	if p.Confirm != "" {
		in := a.newInput(p.Confirm, 64)
		pop.input = &in
		pop.lines = append(pop.lines, "", lipgloss.NewStyle().Foreground(s.p.warn).Render("Type "+p.Confirm+" to confirm."))
		pop.onInput = func(a App, value string) (App, tea.Cmd) {
			if strings.TrimSpace(strings.ToLower(value)) != p.Confirm {
				a.pop.inputErr = "Type " + p.Confirm + " exactly, or press esc to cancel."
				return a, nil
			}
			a.pop = nil
			return a.runLists(p, member)
		}
		pop.footerHint = "enter delete it · esc cancel"
		return pop
	}
	pop.items = []popItem{
		{label: "Make " + changeCount(p.Changes()) + " now", suggested: true, run: func(a App) (App, tea.Cmd) { return a.runLists(p, member) }},
		{label: "Cancel", run: func(a App) (App, tea.Cmd) { return a, nil }},
	}
	return pop
}

// runLists makes a plan in the background.
func (a App) runLists(p lists.Plan, member *memberView) (App, tea.Cmd) {
	ctx, watch, ok := a.begin(p.Title)
	if !ok {
		return a, nil
	}
	log, logErr := a.activityLog()
	return a, tea.Batch(watch, func() tea.Msg {
		if logErr != nil {
			return listRunMsg{plan: p, err: logErr, member: member}
		}
		_, conns, err := a.connect(ctx)
		if err != nil {
			return listRunMsg{plan: p, err: err, member: member}
		}
		svc, err := lists.Find(conns)
		if err != nil {
			return listRunMsg{plan: p, err: err, member: member}
		}
		err = lists.Run(ctx, svc, &p, log, lists.HistoryNextTo(log.Path()))
		return listRunMsg{plan: p, err: err, member: member}
	})
}

// listDonePopup shows how each step went.
func (a App) listDonePopup(p lists.Plan) *popup {
	s := a.styles
	pop := &popup{title: p.Title, sub: capitalFirst(p.Summary()) + ". Everything is in the activity log."}
	for _, st := range p.Steps {
		var icon string
		var style lipgloss.Style
		switch st.Outcome {
		case lists.Succeeded:
			icon, style = "✓", lipgloss.NewStyle().Foreground(s.p.ok).Bold(true)
		case lists.Failed:
			icon, style = "✗", lipgloss.NewStyle().Foreground(s.p.fail).Bold(true)
		default:
			icon, style = "–", s.subtle
		}
		text := st.Text
		switch st.Outcome {
		case lists.Succeeded, lists.Failed:
			text = st.Result
		case lists.Skipped:
			text += " (not tried)"
		}
		pop.lines = append(pop.lines, style.Render(icon+" ")+s.text.Render(text))
	}
	pop.items = []popItem{{label: "Close", run: func(a App) (App, tea.Cmd) { return a, nil }}}
	return pop
}

// newInput is a text box styled like the app's others.
func (a App) newInput(placeholder string, limit int) textinput.Model {
	in := textinput.New()
	in.Prompt = "› "
	in.Placeholder = placeholder
	in.CharLimit = limit
	st := textinput.DefaultStyles(true)
	st.Focused.Prompt = lipgloss.NewStyle().Foreground(a.styles.p.accent).Bold(true)
	st.Focused.Text = lipgloss.NewStyle().Foreground(a.styles.p.text)
	st.Focused.Placeholder = lipgloss.NewStyle().Foreground(a.styles.p.subtle)
	st.Blurred = st.Focused
	in.SetStyles(st)
	return in
}

// countOf is "1 list" or "3 lists".
func countOf(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func capitalFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
