package lists

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/yippieskippie24/aps-tools/internal/activity"
	"github.com/yippieskippie24/aps-tools/internal/check"
	"github.com/yippieskippie24/aps-tools/internal/connectors/cloudflare"
	"github.com/yippieskippie24/aps-tools/internal/progress"
)

// This file plans and makes changes to the mailing lists. Every change is
// a Plan: a list of Steps, worked out from what's in Cloudflare now and
// changing nothing, so it can be shown first. Run then makes the steps in
// order, each checking Cloudflare again before it acts.

// stepKind is what a step does.
type stepKind int

const (
	stepAddAddress    stepKind = iota // add a destination address (Cloudflare emails them)
	stepEdit                          // add and remove members of one list
	stepCreate                        // make a new list
	stepDelete                        // delete a list
	stepSet                           // put a list's members back (undo)
	stepRemoveAddress                 // remove a destination address
)

// Outcome is how a step went.
type Outcome int

const (
	Planned   Outcome = iota // not run yet
	Succeeded                // done
	Failed                   // tried, and it didn't work
	Skipped                  // not tried, because an earlier step failed
)

// Step is one change in a plan.
type Step struct {
	Text    string // what it does, e.g. "Add alex@example.com to photos@example.org"
	Member  string // the member it's about, for the activity log ("" if none)
	Outcome Outcome
	Result  string // what happened, once run

	kind   stepKind
	email  string
	edit   cloudflare.ListEdit
	list   cloudflare.ListPlan
	expect []string // for stepSet: the members now
	want   []string // for stepSet: the members to put back
	undo   bool     // the step undoes an earlier change
}

// Plan is a change to the mailing lists, made of steps.
type Plan struct {
	Title string   // e.g. "Add 2 people to photos@example.org"
	Steps []Step   // the changes, in order; none means nothing to do
	Notes []string // things worth knowing, e.g. "they haven't verified yet"
	// Confirm, if set, is what the webmaster must type to go ahead (the
	// list's name, before deleting a list that still has members).
	Confirm string
}

// Changes is how many steps the plan makes.
func (p Plan) Changes() int { return len(p.Steps) }

// Failed reports whether any step failed.
func (p Plan) Failed() bool {
	for _, s := range p.Steps {
		if s.Outcome == Failed {
			return true
		}
	}
	return false
}

// Summary is one line on how the run went, e.g. "3 changes made".
func (p Plan) Summary() string {
	made, failed := 0, 0
	for _, s := range p.Steps {
		switch s.Outcome {
		case Succeeded:
			made++
		case Failed:
			failed++
		}
	}
	if failed > 0 {
		return fmt.Sprintf("%s made, %d didn't work (later steps weren't tried)", count(made, "change"), failed)
	}
	return count(made, "change") + " made"
}

// count is "1 change" or "3 changes".
func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// addressSteps adds a step to make each email a destination address, for
// those who aren't one yet, and notes those who haven't verified.
func addressSteps(ctx context.Context, svc Service, emails []string, p *Plan) error {
	if len(emails) == 0 {
		return nil
	}
	addrs, err := svc.Destinations(ctx)
	if err != nil {
		return errors.New("couldn't read the destination addresses: " + err.Error())
	}
	have := map[string]bool{}
	var waiting []string
	for _, a := range addrs {
		have[strings.ToLower(a.Email)] = true
		if !a.IsVerified() && slices.Contains(emails, strings.ToLower(a.Email)) {
			waiting = append(waiting, strings.ToLower(a.Email))
		}
	}
	var adding []string
	for _, e := range emails {
		if !have[e] {
			adding = append(adding, e)
			p.Steps = append(p.Steps, Step{kind: stepAddAddress, email: e, Member: e,
				Text: "Add " + e + " as a destination address (Cloudflare emails them a link to verify it)"})
		}
	}
	if len(adding) > 0 {
		p.Notes = append(p.Notes, "List mail reaches "+strings.Join(adding, ", ")+" only once they click Cloudflare's verification link.")
	}
	if len(waiting) > 0 {
		p.Notes = append(p.Notes, strings.Join(waiting, ", ")+" hasn't verified with Cloudflare yet, so list mail won't reach them until they do (Follow-ups can remind them).")
	}
	return nil
}

// editStep is the step for one list edit.
func editStep(e cloudflare.ListEdit, member string) Step {
	text := e.Describe()
	switch {
	case len(e.Add) == 1 && len(e.Remove) == 0:
		text = "Add " + e.Add[0] + " to " + e.List.Address
	case len(e.Remove) == 1 && len(e.Add) == 0:
		text = "Remove " + e.Remove[0] + " from " + e.List.Address
	case len(e.Add) == 1 && len(e.Remove) == 1:
		text = "On " + e.List.Address + ", replace " + e.Remove[0] + " with " + e.Add[0]
	}
	return Step{kind: stepEdit, edit: e, Member: member, Text: text}
}

// ParseAddresses reads addresses typed or pasted in any form: separated by
// commas, semicolons, spaces or new lines, with or without names ("Alex
// Example <alex@example.com>", as Mail copies them). Words without an @
// (the names) are ignored; anything with an @ that isn't a valid address
// is returned in bad.
func ParseAddresses(text string) (good, bad []string) {
	for _, f := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ';' || r == '\n' || r == '\r' || r == ' ' || r == '\t' }) {
		f = strings.Trim(f, "<>\"'()[]")
		if !strings.Contains(f, "@") {
			continue
		}
		e, err := check.NormalizeEmail(f)
		if err != nil {
			bad = append(bad, f)
			continue
		}
		if !slices.Contains(good, e) {
			good = append(good, e)
		}
	}
	return good, bad
}

// PlanMembers plans adding and removing people on one list. Anyone added
// who isn't a destination address yet is added as one first. READ-ONLY.
func PlanMembers(ctx context.Context, svc Service, list string, add, remove []string) (Plan, error) {
	e, err := svc.PlanListEdit(ctx, list, add, remove)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{Title: e.List.Address + ": nothing to change"}
	switch {
	case len(e.Add) > 0 && len(e.Remove) > 0:
		p.Title = "Change " + e.List.Address + ": add " + people(len(e.Add)) + ", remove " + people(len(e.Remove))
	case len(e.Add) > 0:
		p.Title = "Add " + people(len(e.Add)) + " to " + e.List.Address
	case len(e.Remove) > 0:
		p.Title = "Remove " + people(len(e.Remove)) + " from " + e.List.Address
	}
	if err := addressSteps(ctx, svc, e.Add, &p); err != nil {
		return p, err
	}
	if !e.Nothing() {
		member := ""
		if len(e.Add)+len(e.Remove) == 1 {
			member = append(e.Add, e.Remove...)[0]
		}
		p.Steps = append(p.Steps, editStep(e, member))
	}
	return p, nil
}

// PlanMemberLists plans putting one member on exactly the lists in want
// (addresses or names) and taking them off every other list. READ-ONLY.
func PlanMemberLists(ctx context.Context, svc Service, email string, want []string) (Plan, error) {
	email, err := check.NormalizeEmail(email)
	if err != nil {
		return Plan{}, err
	}
	all, err := svc.Lists(ctx)
	if err != nil {
		return Plan{}, err
	}
	wanted := map[string]bool{}
	for _, w := range want {
		l, ok := cloudflare.FindList(all, w)
		if !ok {
			return Plan{}, fmt.Errorf("there's no %s mailing list", w)
		}
		wanted[l.Name] = true
	}
	p := Plan{Title: "Mailing lists for " + email}
	var edits []Step
	adding := false
	for _, l := range all {
		if l.Has(email) == wanted[l.Name] {
			continue
		}
		var e cloudflare.ListEdit
		if wanted[l.Name] {
			e, err = svc.PlanListEdit(ctx, l.Name, []string{email}, nil)
			adding = true
		} else {
			e, err = svc.PlanListEdit(ctx, l.Name, nil, []string{email})
		}
		if err != nil {
			return p, err
		}
		edits = append(edits, editStep(e, email))
	}
	if adding {
		if err := addressSteps(ctx, svc, []string{email}, &p); err != nil {
			return p, err
		}
	}
	p.Steps = append(p.Steps, edits...)
	return p, nil
}

// PlanOffboard plans taking someone who has left APS off every list, and
// (if removeAddress) removing their destination address too, so nothing
// is forwarded to them. Their forum and help-desk accounts aren't
// touched. READ-ONLY.
func PlanOffboard(ctx context.Context, svc Service, email string, removeAddress bool) (Plan, error) {
	p, err := PlanMemberLists(ctx, svc, email, nil)
	if err != nil {
		return p, err
	}
	p.Title = "Take " + email + " off every mailing list"
	if removeAddress {
		addrs, err := svc.Destinations(ctx)
		if err != nil {
			return p, err
		}
		for _, a := range addrs {
			if strings.EqualFold(a.Email, email) {
				p.Title += " and remove their Cloudflare address"
				p.Steps = append(p.Steps, Step{kind: stepRemoveAddress, email: email, Member: email,
					Text: "Remove " + email + " as a destination address"})
			}
		}
	}
	p.Notes = append(p.Notes, "Their forum and help-desk accounts aren't changed, and the membership sheet is the membership chair's to update.")
	return p, nil
}

// PlanAddressChange plans moving a member from their old address to a new
// one on every list they're on. The new address is added as a destination
// address (Cloudflare emails them to verify it); the old one is left as
// it is. READ-ONLY.
func PlanAddressChange(ctx context.Context, svc Service, oldEmail, newEmail string) (Plan, error) {
	oldEmail, err := check.NormalizeEmail(oldEmail)
	if err != nil {
		return Plan{}, err
	}
	newEmail, err = check.NormalizeEmail(newEmail)
	if err != nil {
		return Plan{}, errors.New("the new address: " + err.Error())
	}
	if oldEmail == newEmail {
		return Plan{}, errors.New("that's the same address")
	}
	all, err := svc.Lists(ctx)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{Title: "Change " + oldEmail + " to " + newEmail + " on every mailing list"}
	var edits []Step
	for _, l := range all {
		if !l.Has(oldEmail) {
			continue
		}
		e, err := svc.PlanListEdit(ctx, l.Name, []string{newEmail}, []string{oldEmail})
		if err != nil {
			return p, err
		}
		edits = append(edits, editStep(e, newEmail))
	}
	if len(edits) == 0 {
		p.Notes = append(p.Notes, oldEmail+" isn't on any mailing list, so there's nothing to move.")
		return p, nil
	}
	if err := addressSteps(ctx, svc, []string{newEmail}, &p); err != nil {
		return p, err
	}
	p.Steps = append(p.Steps, edits...)
	p.Notes = append(p.Notes,
		"Their old address stays a destination address; remove it later from their popup if you like.",
		"Ask the membership chair to update the sheet, and send them the \"Changing your email address\" email (it explains the forum).")
	return p, nil
}

// PlanCreate plans a new list called name with members (who may be none).
// READ-ONLY.
func PlanCreate(ctx context.Context, svc Service, name string, members []string) (Plan, error) {
	lp, err := svc.PlanCreateList(ctx, name, members)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{Title: "Make the " + lp.Address + " mailing list"}
	if lp.Nothing {
		p.Notes = append(p.Notes, lp.Address+" already exists.")
		return p, nil
	}
	if err := addressSteps(ctx, svc, lp.Members, &p); err != nil {
		return p, err
	}
	text := "Make " + lp.Address + ": add " + lp.Variable + " to the \"" + lp.Worker + "\" Worker, then a routing rule sending " + lp.Address + " to it"
	if lp.Partly {
		text = "Finish making " + lp.Address + ": " + lp.Variable + " is already on the Worker; add the routing rule"
	}
	p.Steps = append(p.Steps, Step{kind: stepCreate, list: lp, Text: text})
	if len(lp.Members) == 0 {
		p.Notes = append(p.Notes, "It starts with nobody on it: add people afterwards. Until then, mail to it reaches no one.")
	}
	return p, nil
}

// PlanDelete plans deleting the list called name. The all-members list
// can't be deleted. A list with members must be confirmed by typing its
// name. READ-ONLY.
func PlanDelete(ctx context.Context, svc Service, name string) (Plan, error) {
	lp, err := svc.PlanDeleteList(ctx, name)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{Title: "Delete the " + lp.Address + " mailing list"}
	if lp.Nothing {
		p.Notes = append(p.Notes, lp.Address+" doesn't exist.")
		return p, nil
	}
	text := "Delete " + lp.Address + ": its routing rule, then " + lp.Variable + " on the \"" + lp.Worker + "\" Worker"
	if lp.Partly {
		text = "Finish deleting " + lp.Address + ": its routing rule is already gone; remove " + lp.Variable
	}
	p.Steps = append(p.Steps, Step{kind: stepDelete, list: lp, Text: text})
	p.Notes = append(p.Notes, "Mail sent to "+lp.Address+" afterwards goes wherever the catch-all rule sends it.")
	if len(lp.Members) > 0 {
		p.Notes = append(p.Notes, fmt.Sprintf("It has %s. Their addresses stay in Cloudflare (they may be on other lists), and Undo can make the list again with them on it.", count(len(lp.Members), "member")))
		p.Confirm = lp.Name
	}
	return p, nil
}

// PlanUndo plans undoing the last change the tool made to the list at
// address, as recorded in the history. It refuses if the list has changed
// since (in Cloudflare or by hand), rather than lose that change.
// READ-ONLY.
func PlanUndo(ctx context.Context, svc Service, hist *History, address string) (Plan, error) {
	last, ok, err := hist.Last(address)
	if err != nil {
		return Plan{}, err
	}
	if !ok {
		return Plan{}, fmt.Errorf("the tool hasn't changed %s yet, so there's nothing to undo", address)
	}
	all, err := svc.Lists(ctx)
	if err != nil {
		return Plan{}, err
	}
	now, exists := cloudflare.FindList(all, address)
	name := strings.SplitN(address, "@", 2)[0]
	p := Plan{Title: "Undo: " + last.What}
	switch {
	case last.Deleted():
		if exists {
			return p, fmt.Errorf("%s has been made again since it was deleted, so there's nothing to undo", address)
		}
		lp, err := svc.PlanCreateList(ctx, name, last.Before)
		if err != nil {
			return p, err
		}
		p.Steps = append(p.Steps, Step{kind: stepCreate, list: lp, undo: true,
			Text: fmt.Sprintf("Make %s again, with its %s", lp.Address, count(len(lp.Members), "member"))})
	case last.Created():
		if !exists {
			return p, fmt.Errorf("%s has already been deleted", address)
		}
		if !sameSet(now.Members, last.After) {
			return p, fmt.Errorf("people have been added to or removed from %s since it was made, so the tool won't delete it as an undo (use Delete instead)", address)
		}
		lp, err := svc.PlanDeleteList(ctx, name)
		if err != nil {
			return p, err
		}
		p.Steps = append(p.Steps, Step{kind: stepDelete, list: lp, undo: true, Text: "Delete " + lp.Address + " again"})
	default:
		if !exists {
			return p, fmt.Errorf("%s has been deleted since", address)
		}
		if !sameSet(now.Members, last.After) {
			return p, fmt.Errorf("%s has changed since then, so the tool won't put it back (that would undo the later change too)", address)
		}
		add, remove := diff(last.After, last.Before)
		var parts []string
		if len(add) > 0 {
			parts = append(parts, "put back "+strings.Join(add, ", "))
		}
		if len(remove) > 0 {
			parts = append(parts, "take off "+strings.Join(remove, ", "))
		}
		p.Steps = append(p.Steps, Step{kind: stepSet, expect: last.After, want: last.Before, undo: true,
			edit: cloudflare.ListEdit{List: now}, Text: "On " + address + ", " + strings.Join(parts, "; ")})
	}
	return p, nil
}

// Run makes the plan's steps in order, recording each in the activity log
// and each list change in the history. It stops at the first step that
// fails (later steps may depend on it), marking the rest skipped. The plan
// is updated with each step's outcome. This CHANGES Cloudflare.
func Run(ctx context.Context, svc Service, p *Plan, log *activity.Log, hist *History) error {
	var first error
	for i := range p.Steps {
		s := &p.Steps[i]
		if first != nil {
			s.Outcome = Skipped
			continue
		}
		progress.Report(ctx, s.Text)
		did, change, err := apply(ctx, svc, *s)
		entry := activity.Entry{Member: s.Member, System: svc.Name(), OK: err == nil, What: did}
		if err != nil {
			s.Outcome, s.Result = Failed, err.Error()
			entry.What = s.Text + ": " + err.Error()
			first = err
		} else {
			s.Outcome, s.Result = Succeeded, did
			if change != nil {
				change.What = s.Text
				change.Undo = s.undo
				if herr := hist.Record(*change); herr != nil {
					s.Result += " (But the list history couldn't be written, so this can't be undone from the tool: " + herr.Error() + ")"
				}
			}
		}
		if lerr := log.Add(entry); lerr != nil && first == nil {
			s.Result += " (Not recorded in the activity log: " + lerr.Error() + ")"
		}
	}
	return first
}

// apply makes one step, returning what it said and, for a change to a
// list, the record for the history (nil when nothing changed).
func apply(ctx context.Context, svc Service, s Step) (string, *Change, error) {
	switch s.kind {
	case stepAddAddress:
		did, err := svc.AddDestination(ctx, s.email)
		return did, nil, err
	case stepRemoveAddress:
		did, err := svc.RemoveDestination(ctx, s.email)
		return did, nil, err
	case stepEdit:
		did, done, err := svc.ApplyListEdit(ctx, s.edit)
		if err != nil || done.Nothing() {
			return did, nil, err
		}
		return did, &Change{List: done.List.Address, Before: members(done.List.Members), After: members(done.Members)}, nil
	case stepSet:
		did, err := svc.SetListMembers(ctx, s.edit.List.Address, s.expect, s.want)
		if err != nil || strings.Contains(did, "nothing to do") {
			return did, nil, err
		}
		return did, &Change{List: s.edit.List.Address, Before: members(s.expect), After: members(s.want)}, nil
	case stepCreate:
		did, done, err := svc.CreateList(ctx, s.list)
		if err != nil || done.Nothing {
			return did, nil, err
		}
		return did, &Change{List: done.Address, Before: nil, After: members(done.Members)}, nil
	case stepDelete:
		did, done, err := svc.DeleteList(ctx, s.list)
		if err != nil || done.Nothing {
			return did, nil, err
		}
		return did, &Change{List: done.Address, Before: members(done.Members), After: nil}, nil
	}
	return "", nil, errors.New("unknown step")
}

// members is addrs as a list that's never nil, so the history can tell
// "an empty list" from "no list".
func members(addrs []string) []string {
	if addrs == nil {
		return []string{}
	}
	return slices.Clone(addrs)
}

// diff returns what's in to but not from (to add), and in from but not to
// (to remove).
func diff(from, to []string) (add, remove []string) {
	for _, a := range to {
		if !slices.Contains(from, a) {
			add = append(add, a)
		}
	}
	for _, a := range from {
		if !slices.Contains(to, a) {
			remove = append(remove, a)
		}
	}
	return add, remove
}

// sameSet reports whether a and b hold the same addresses, in any order.
func sameSet(a, b []string) bool {
	add, remove := diff(a, b)
	return len(add) == 0 && len(remove) == 0 && len(a) == len(b)
}

// people is "1 person" or "3 people".
func people(n int) string {
	if n == 1 {
		return "1 person"
	}
	return fmt.Sprintf("%d people", n)
}
