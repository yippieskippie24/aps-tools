package cloudflare

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// This file manages mailing lists as a whole: changing many members of a
// list at once, creating and deleting lists, and adding or removing
// destination addresses. See docs/decisions/0021-managing-mailing-lists.md.
//
// A list is two things in Cloudflare (lists.go): a routing rule sending
// the group address to the list Worker, and a LIST_ Text variable on that
// Worker holding the members. Every change here follows the same safety
// rules as listedit.go: read everything fresh, change only what was
// planned, read it back to check, and never repeat a change that's
// already been made (so running a change twice is harmless).

// ListEdit is a planned (or made) change to the members of one list.
type ListEdit struct {
	List    MailingList // the list, as it was before
	Add     []string    // addresses to add (not on the list yet)
	Remove  []string    // addresses to take off (on the list now)
	Members []string    // everyone on the list afterwards
}

// Nothing reports whether the edit changes nothing.
func (e ListEdit) Nothing() bool { return len(e.Add) == 0 && len(e.Remove) == 0 }

// Describe says what the edit does, e.g. "photos@example.org: add 2,
// remove 1 (12 → 13 members)".
func (e ListEdit) Describe() string {
	if e.Nothing() {
		return e.List.Address + ": nothing to change."
	}
	var parts []string
	if len(e.Add) > 0 {
		parts = append(parts, "add "+strings.Join(e.Add, ", "))
	}
	if len(e.Remove) > 0 {
		parts = append(parts, "remove "+strings.Join(e.Remove, ", "))
	}
	return fmt.Sprintf("%s: %s (%d → %d members)", e.List.Address, strings.Join(parts, "; "), len(e.List.Members), len(e.Members))
}

// Lists reads every mailing list. READ-ONLY.
func (c *Connector) Lists(ctx context.Context) ([]MailingList, error) {
	lists, err := c.client.LoadLists(ctx, c.cfg.AccountID, c.cfg.ZoneID)
	if err != nil {
		return nil, errors.New("couldn't read the mailing lists: " + err.Error())
	}
	return lists, nil
}

// Destinations reads every destination address (the inboxes Cloudflare
// may forward to, verified or not). READ-ONLY.
func (c *Connector) Destinations(ctx context.Context) ([]Address, error) {
	return c.client.ListAddresses(ctx, c.cfg.AccountID)
}

// MembersList is the all-members list's name, e.g. "news".
func (c *Connector) MembersList() string { return c.cfg.MembersListName() }

// Domain is the domain the lists are on, e.g. "example.org".
func (c *Connector) Domain() string { return c.cfg.ZoneName }

// changeable checks that the tool can read and change a list.
func changeable(l MailingList) error {
	switch {
	case l.Secret:
		return fmt.Errorf("%s is a Secret on the %q Worker, so the tool can't read or change it: make it a Text variable", l.Variable, l.Worker)
	case !l.Defined:
		return fmt.Errorf("the %q Worker has no %s variable yet: add it in the Worker's settings (Variables and Secrets) first", l.Worker, l.Variable)
	}
	return nil
}

// PlanListEdit works out the edit to add and remove the given addresses
// on the list called name ("photos" or "photos@example.org"). Addresses
// already the way they should be are left out of the plan. READ-ONLY.
func (c *Connector) PlanListEdit(ctx context.Context, name string, add, remove []string) (ListEdit, error) {
	lists, err := c.Lists(ctx)
	if err != nil {
		return ListEdit{}, err
	}
	l, ok := FindList(lists, name)
	if !ok {
		return ListEdit{}, fmt.Errorf("there's no %s@ mailing list in Cloudflare (no routing rule sends it to a Worker)", listName(name))
	}
	if err := changeable(l); err != nil {
		return ListEdit{}, err
	}
	return planEdit(l, add, remove)
}

// planEdit is PlanListEdit's arithmetic, without the network.
func planEdit(l MailingList, add, remove []string) (ListEdit, error) {
	e := ListEdit{List: l}
	drop := map[string]bool{}
	for _, a := range normalize(remove) {
		if l.Has(a) {
			drop[a] = true
			e.Remove = append(e.Remove, a)
		}
	}
	for _, m := range l.Members {
		if !drop[m] {
			e.Members = append(e.Members, m)
		}
	}
	for _, a := range normalize(add) {
		if !slices.Contains(e.Members, a) && !drop[a] {
			e.Add = append(e.Add, a)
			e.Members = append(e.Members, a)
		}
	}
	if value := strings.Join(e.Members, ", "); len(value) > maxListBytes {
		return e, fmt.Errorf("%s would be %d characters, over Cloudflare's limit of about 5,000 for one variable: the list needs splitting (see docs/decisions/0007-mailing-lists-in-worker-variables.md)", l.Variable, len(value))
	}
	return e, nil
}

// ApplyListEdit makes a planned edit. It plans again from what's in
// Cloudflare now first, so it never repeats or undoes anything (someone
// added meanwhile stays added). It returns what it said and the edit it
// really made (from that fresh plan), for the record. This CHANGES the
// list Worker.
func (c *Connector) ApplyListEdit(ctx context.Context, e ListEdit) (string, ListEdit, error) {
	fresh, err := c.PlanListEdit(ctx, e.List.Address, e.Add, e.Remove)
	if err != nil {
		return "", fresh, err
	}
	if fresh.Nothing() {
		return fresh.Describe(), fresh, nil
	}
	if err := c.saveVariable(ctx, fresh.List.Worker, fresh.List.Variable, varReplace, strings.Join(fresh.Members, ", ")); err != nil {
		return "", fresh, err
	}
	return "Changed " + fresh.Describe(), fresh, nil
}

// SetListMembers replaces a list's members with want, but only if they're
// still exactly expect (as when the change being undone was made). It's
// for undoing a change: if anyone changed the list since, it refuses
// rather than overwrite their work. This CHANGES the list Worker.
func (c *Connector) SetListMembers(ctx context.Context, name string, expect, want []string) (string, error) {
	lists, err := c.Lists(ctx)
	if err != nil {
		return "", err
	}
	l, ok := FindList(lists, name)
	if !ok {
		return "", fmt.Errorf("there's no %s@ mailing list in Cloudflare any more", listName(name))
	}
	if err := changeable(l); err != nil {
		return "", err
	}
	want = normalize(want)
	if sameMembers(l.Members, want) {
		return l.Address + " already has those members; nothing to do.", nil
	}
	if !sameMembers(l.Members, normalize(expect)) {
		return "", fmt.Errorf("%s has changed since then, so the tool won't put it back (that would undo the later change too)", l.Address)
	}
	value := strings.Join(want, ", ")
	if len(value) > maxListBytes {
		return "", fmt.Errorf("%s would be over Cloudflare's limit of about 5,000 characters", l.Variable)
	}
	if err := c.saveVariable(ctx, l.Worker, l.Variable, varReplace, value); err != nil {
		return "", err
	}
	return fmt.Sprintf("Put %s back as it was (%d → %d members).", l.Address, len(l.Members), len(want)), nil
}

// localPart is what may come before the @ of a new list's address: letters,
// digits, dots, dashes and underscores, starting and ending with a letter
// or digit.
var localPart = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

// ListPlan is a planned new list, or a list to delete.
type ListPlan struct {
	Name     string   // e.g. "photos"
	Address  string   // e.g. "photos@example.org"
	Worker   string   // the list Worker
	Variable string   // e.g. "LIST_PHOTOS"
	Members  []string // its members (to start with, or that it has now)
	// Partly is set when an earlier attempt was cut off half-way: for a
	// new list, its variable exists but its rule doesn't; for a list being
	// deleted, its rule is gone but its variable isn't.
	Partly bool
	// Nothing is set when there's nothing to do (already made, or already
	// deleted).
	Nothing bool
}

// listWorker is the Worker that runs the lists: the one the all-members
// list uses, or the only one in use.
func (c *Connector) listWorker(lists []MailingList) (string, error) {
	if l, ok := FindList(lists, c.cfg.MembersListName()); ok {
		return l.Worker, nil
	}
	workers := map[string]bool{}
	for _, l := range lists {
		workers[l.Worker] = true
	}
	if len(workers) == 1 {
		return lists[0].Worker, nil
	}
	return "", errors.New("couldn't tell which Worker runs the mailing lists (set up the all-members list first: docs/setup/cloudflare.md)")
}

// PlanCreateList checks that a new list called name can be made, starting
// with members. READ-ONLY.
func (c *Connector) PlanCreateList(ctx context.Context, name string, members []string) (ListPlan, error) {
	name = listName(name)
	if !localPart.MatchString(name) {
		return ListPlan{}, errors.New("a list's name can use letters, digits, dots, dashes and underscores, and must start and end with a letter or digit (e.g. photo-walks)")
	}
	if c.cfg.ZoneName == "" {
		return ListPlan{}, errors.New("the APS domain isn't in the settings (run: aps-tools setup cloudflare)")
	}
	lists, err := c.Lists(ctx)
	if err != nil {
		return ListPlan{}, err
	}
	worker, err := c.listWorker(lists)
	if err != nil {
		return ListPlan{}, err
	}
	p := ListPlan{Name: name, Address: name + "@" + strings.ToLower(c.cfg.ZoneName), Worker: worker, Variable: ListVariable(name), Members: normalize(members)}
	if value := strings.Join(p.Members, ", "); len(value) > maxListBytes {
		return p, errors.New("that's too many addresses for one list (over Cloudflare's limit of about 5,000 characters)")
	}

	// The address mustn't already have a rule (a list, or a forward).
	rules, err := c.client.ListRules(ctx, c.cfg.ZoneID)
	if err != nil {
		return p, err
	}
	for _, r := range rules {
		for _, m := range r.Matchers {
			if m.Type == "literal" && strings.EqualFold(m.Value, p.Address) {
				if l, ok := FindList(lists, name); ok && l.Worker == worker && l.Defined && sameMembers(l.Members, p.Members) {
					p.Nothing = true // already made, exactly like this
					return p, nil
				}
				return p, fmt.Errorf("%s is already in use: a routing rule (%q) handles it", p.Address, ruleName(r))
			}
		}
	}
	// Nor may its variable belong to another list (board-members and
	// board_members would share LIST_BOARD_MEMBERS).
	for _, l := range lists {
		if l.Variable == p.Variable {
			return p, fmt.Errorf("%s would share the %s variable with %s; choose another name", p.Address, p.Variable, l.Address)
		}
	}
	bindings, err := c.client.GetWorkerBindings(ctx, c.cfg.AccountID, worker)
	if err != nil {
		return p, err
	}
	for _, b := range bindings {
		if b.Name != p.Variable {
			continue
		}
		// Left over from an earlier attempt (or a deleted list): carry on
		// if it holds what's wanted, or nothing.
		if b.Type != "plain_text" {
			return p, fmt.Errorf("the %q Worker already has a %s setting that isn't a Text variable; remove it in Cloudflare first", worker, p.Variable)
		}
		if have := parseMembers(b.Text); len(have) > 0 && !sameMembers(have, p.Members) {
			return p, fmt.Errorf("the %q Worker already has a %s variable with other addresses in it; remove it in Cloudflare (Variables and Secrets), or choose another name", worker, p.Variable)
		}
		p.Partly = true
	}
	return p, nil
}

// CreateList makes the list planned by PlanCreateList: first its variable
// on the list Worker (so the list exists before any mail arrives), then
// the routing rule that sends its address there. It checks again first.
// This CHANGES the list Worker and the zone's routing.
func (c *Connector) CreateList(ctx context.Context, p ListPlan) (string, ListPlan, error) {
	fresh, err := c.PlanCreateList(ctx, p.Name, p.Members)
	if err != nil {
		return "", fresh, err
	}
	if fresh.Nothing {
		return fresh.Address + " already exists; nothing to do.", fresh, nil
	}
	value := strings.Join(fresh.Members, ", ")
	if fresh.Partly {
		err = c.saveVariable(ctx, fresh.Worker, fresh.Variable, varReplace, value)
	} else {
		err = c.saveVariable(ctx, fresh.Worker, fresh.Variable, varCreate, value)
	}
	if err != nil {
		return "", fresh, err
	}
	if _, err := c.client.CreateWorkerRule(ctx, c.cfg.ZoneID, fresh.Address+" mailing list", fresh.Address, fresh.Worker); err != nil {
		msg := err.Error()
		if strings.Contains(msg, "missing a permission") {
			msg = "the API token needs Email Routing Rules: Edit (see docs/setup/cloudflare.md, step 1)"
		}
		return "", fresh, fmt.Errorf("%s was added to the %q Worker, but the routing rule for %s couldn't be made (%s). Try again once that's fixed: the tool carries on from where it stopped", fresh.Variable, fresh.Worker, fresh.Address, msg)
	}
	return fmt.Sprintf("Made %s (%s on the %q Worker, %d members).", fresh.Address, fresh.Variable, fresh.Worker, len(fresh.Members)), fresh, nil
}

// PlanDeleteList checks what deleting the list called name would remove.
// The all-members list can't be deleted. READ-ONLY.
func (c *Connector) PlanDeleteList(ctx context.Context, name string) (ListPlan, error) {
	name = listName(name)
	if strings.EqualFold(name, c.cfg.MembersListName()) {
		return ListPlan{}, fmt.Errorf("%s@ is the all-members list, so the tool won't delete it", name)
	}
	lists, err := c.Lists(ctx)
	if err != nil {
		return ListPlan{}, err
	}
	if l, ok := FindList(lists, name); ok {
		if l.Secret {
			return ListPlan{}, fmt.Errorf("%s is a Secret, so the tool won't change the %q Worker", l.Variable, l.Worker)
		}
		return ListPlan{Name: name, Address: l.Address, Worker: l.Worker, Variable: l.Variable, Members: l.Members}, nil
	}
	// No rule: perhaps an earlier delete stopped after removing it.
	p := ListPlan{Name: name, Address: name + "@" + strings.ToLower(c.cfg.ZoneName), Variable: ListVariable(name), Nothing: true}
	worker, err := c.listWorker(lists)
	if err != nil {
		return p, nil
	}
	p.Worker = worker
	bindings, err := c.client.GetWorkerBindings(ctx, c.cfg.AccountID, worker)
	if err != nil {
		return p, err
	}
	for _, b := range bindings {
		if b.Name == p.Variable && b.Type == "plain_text" {
			p.Nothing, p.Partly, p.Members = false, true, parseMembers(b.Text)
		}
	}
	return p, nil
}

// DeleteList deletes the list planned by PlanDeleteList: first its
// routing rule (so mail to it stops being sent to the Worker; it then goes
// to the catch-all), then its variable. It checks again first. Members'
// destination addresses are left alone: they may be on other lists. This
// CHANGES the zone's routing and the list Worker.
func (c *Connector) DeleteList(ctx context.Context, p ListPlan) (string, ListPlan, error) {
	fresh, err := c.PlanDeleteList(ctx, p.Name)
	if err != nil {
		return "", fresh, err
	}
	if fresh.Nothing {
		return fresh.Address + " is already gone; nothing to do.", fresh, nil
	}
	if !fresh.Partly {
		lists, err := c.Lists(ctx)
		if err != nil {
			return "", fresh, err
		}
		l, _ := FindList(lists, fresh.Name)
		if l.RuleID == "" {
			return "", fresh, errors.New("Cloudflare didn't say which routing rule handles " + fresh.Address + "; delete it in the dashboard (Email → Email Routing → Routing rules)")
		}
		if err := c.client.DeleteRule(ctx, c.cfg.ZoneID, l.RuleID); err != nil {
			if strings.Contains(err.Error(), "missing a permission") {
				return "", fresh, errors.New("Cloudflare refused to delete the routing rule: the API token needs Email Routing Rules: Edit (see docs/setup/cloudflare.md, step 1)")
			}
			return "", fresh, errors.New("couldn't delete the routing rule for " + fresh.Address + ": " + err.Error())
		}
	}
	if err := c.saveVariable(ctx, fresh.Worker, fresh.Variable, varRemove, ""); err != nil {
		return "", fresh, fmt.Errorf("the routing rule for %s was deleted (mail to it no longer reaches anyone), but %s couldn't be removed from the Worker: %v. Try again: the tool carries on from where it stopped", fresh.Address, fresh.Variable, err)
	}
	return fmt.Sprintf("Deleted %s (its routing rule, and %s, which had %d members).", fresh.Address, fresh.Variable, len(fresh.Members)), fresh, nil
}

// AddDestination adds email as a destination address, which makes
// Cloudflare email them a verification link. Someone already added is left
// alone (so they don't get a second email). This CHANGES the account.
func (c *Connector) AddDestination(ctx context.Context, email string) (string, error) {
	addrs, err := c.client.ListAddresses(ctx, c.cfg.AccountID)
	if err != nil {
		return "", err
	}
	if dest, _ := findDestination(addrs, email); dest != destMissing {
		return email + " is already a destination address; nothing to do.", nil
	}
	if _, err := c.client.CreateAddress(ctx, c.cfg.AccountID, email); err != nil {
		return "", errors.New("couldn't add " + email + " as a destination address: " + err.Error())
	}
	return "Added " + email + " as a destination address; Cloudflare is emailing them a verification link.", nil
}

// RemoveDestination removes email's destination address, for someone who
// has left APS. It refuses while they're still on a list, or a routing
// rule forwards to them, because removing it would stop that mail. This
// CHANGES the account.
func (c *Connector) RemoveDestination(ctx context.Context, email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	addrs, err := c.client.ListAddresses(ctx, c.cfg.AccountID)
	if err != nil {
		return "", err
	}
	dest, addr := findDestination(addrs, email)
	switch {
	case dest == destMissing:
		return email + " isn't a destination address; nothing to do.", nil
	case addr.ID == "":
		return "", errors.New("Cloudflare didn't say which address record this is; remove it in the dashboard (Email → Email Routing → Destination addresses)")
	}
	lists, err := c.Lists(ctx)
	if err != nil {
		return "", err
	}
	var on []string
	for _, l := range lists {
		if l.Has(email) {
			on = append(on, l.Address)
		}
	}
	if len(on) > 0 {
		return "", fmt.Errorf("they're still on %s, so the tool won't remove their address", strings.Join(on, ", "))
	}
	if rule, used, err := c.ruleForwardingTo(ctx, email); err != nil {
		return "", errors.New("couldn't check the routing rules first: " + err.Error())
	} else if used {
		return "", fmt.Errorf("the routing rule %q forwards to this address, so the tool won't remove it", rule)
	}
	if err := c.client.DeleteAddress(ctx, c.cfg.AccountID, addr.ID); err != nil {
		return "", errors.New("couldn't remove their destination address: " + err.Error())
	}
	return "Removed " + email + " as a destination address.", nil
}

// listName is the part of name before any @, lower-cased.
func listName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if i := strings.Index(name, "@"); i >= 0 {
		name = name[:i]
	}
	return name
}

// ruleName is a rule's name, or a stand-in for an unnamed one.
func ruleName(r Rule) string {
	if r.Name == "" {
		return "unnamed"
	}
	return r.Name
}

// normalize lower-cases and trims addresses, dropping blanks and repeats.
func normalize(addrs []string) []string {
	return parseMembers(strings.Join(addrs, ","))
}

// sameMembers reports whether a and b hold the same addresses, in any order.
func sameMembers(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}
