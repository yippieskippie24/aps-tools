// Package lists manages APS's mailing lists (news@, photos@, …): what the
// Mailing lists screen shows, and the changes the webmaster can make to
// them. It's shared by the app and the `aps-tools lists` commands, so both
// behave the same. See docs/decisions/0021-managing-mailing-lists.md.
//
// Each change follows the tool's safety rules: it's planned first (the
// plan changes nothing and can be shown as a preview), the webmaster
// agrees, then each step checks Cloudflare again before acting, so
// running a plan twice is harmless. Every step is recorded in the activity
// log, and every change to a list is also kept in the list history
// (history.go), so it can be undone.
//
// The Cloudflare work itself (reading the lists, saving the list Worker's
// settings, making routing rules) is done by the Cloudflare connector, in
// internal/connectors/cloudflare (lists.go, listedit.go, manage.go).
package lists

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/yippieskippie24/aps-tools/internal/connectors"
	"github.com/yippieskippie24/aps-tools/internal/connectors/cloudflare"
	"github.com/yippieskippie24/aps-tools/internal/progress"
	"github.com/yippieskippie24/aps-tools/internal/roster"
)

// Service is what this package needs from Cloudflare. The Cloudflare
// connector provides it; tests use a pretend one.
type Service interface {
	Name() string
	MembersList() string
	Domain() string
	Lists(ctx context.Context) ([]cloudflare.MailingList, error)
	Destinations(ctx context.Context) ([]cloudflare.Address, error)
	PlanListEdit(ctx context.Context, name string, add, remove []string) (cloudflare.ListEdit, error)
	ApplyListEdit(ctx context.Context, e cloudflare.ListEdit) (string, cloudflare.ListEdit, error)
	SetListMembers(ctx context.Context, name string, expect, want []string) (string, error)
	PlanCreateList(ctx context.Context, name string, members []string) (cloudflare.ListPlan, error)
	CreateList(ctx context.Context, p cloudflare.ListPlan) (string, cloudflare.ListPlan, error)
	PlanDeleteList(ctx context.Context, name string) (cloudflare.ListPlan, error)
	DeleteList(ctx context.Context, p cloudflare.ListPlan) (string, cloudflare.ListPlan, error)
	AddDestination(ctx context.Context, email string) (string, error)
	RemoveDestination(ctx context.Context, email string) (string, error)
}

// ErrNotConnected means Cloudflare isn't set up, so there are no lists to
// manage.
var ErrNotConnected = errors.New("the mailing lists are in Cloudflare, which isn't connected yet (run: aps-tools setup cloudflare)")

// Find returns the Cloudflare connector among conns, if it's set up.
func Find(conns []connectors.Connector) (Service, error) {
	for _, c := range conns {
		if s, ok := c.(Service); ok && c.ID() == cloudflare.ID {
			if len(c.Missing()) > 0 {
				return nil, errors.New("Cloudflare isn't fully set up: it needs " + strings.Join(c.Missing(), ", "))
			}
			return s, nil
		}
	}
	return nil, ErrNotConnected
}

// Status is where a list member's address stands with Cloudflare, which
// only forwards to verified destination addresses.
type Status int

const (
	Verified   Status = iota // Cloudflare forwards to them
	Unverified               // added, but they haven't clicked the verification link: no mail yet
	NotAdded                 // not a destination address at all: no mail
)

// String is how a status is shown.
func (s Status) String() string {
	switch s {
	case Verified:
		return "verified"
	case Unverified:
		return "hasn't verified"
	default:
		return "not a destination address"
	}
}

// Member is one address on a list.
type Member struct {
	Email   string
	Name    string // from the membership sheet; "" if they aren't on it
	OnSheet bool
	Status  Status
}

// Who is "Name <email>", or just the email.
func (m Member) Who() string {
	if m.Name != "" {
		return m.Name + " <" + m.Email + ">"
	}
	return m.Email
}

// List is one mailing list and its members, as the screen shows it.
type List struct {
	cloudflare.MailingList
	Rows       []Member // its members, sorted by name (address if no name)
	AllMembers bool     // the all-members list (news@): it can't be deleted
	Unverified int      // members Cloudflare won't forward to yet
	NotOnSheet int      // members who aren't on the membership sheet
	Size       int      // characters in its LIST_ variable (the limit is about 5,000)
}

// Problem says why the tool can't change this list, or "".
func (l List) Problem() string {
	switch {
	case l.Secret:
		return l.Variable + " is a Secret, so the tool can't read or change it"
	case !l.Defined:
		return "the Worker has no " + l.Variable + " variable"
	}
	return ""
}

// Overview is every mailing list, with each member's name (from the sheet)
// and whether Cloudflare will deliver to them.
type Overview struct {
	Lists       []List
	MembersList string // e.g. "news"
	Domain      string
	// People is everyone on the membership sheet, for choosing whom to add.
	People []connectors.DirectoryEntry
	// SheetProblem says why the sheet couldn't be read, so names and the
	// "not on the sheet" counts are missing; "" when it was read.
	SheetProblem string
	Destinations map[string]Status // every destination address
	CheckedAt    time.Time
}

// Load reads every list, the destination addresses, and the membership
// sheet. A sheet that can't be read is reported, not an error: the lists
// are still shown, without names. READ-ONLY.
func Load(ctx context.Context, conns []connectors.Connector) (Overview, error) {
	svc, err := Find(conns)
	if err != nil {
		return Overview{}, err
	}
	o := Overview{MembersList: svc.MembersList(), Domain: svc.Domain(), CheckedAt: time.Now()}
	progress.Report(ctx, "Reading the mailing lists from Cloudflare")
	raw, err := svc.Lists(ctx)
	if err != nil {
		return o, err
	}
	progress.Report(ctx, "Reading Cloudflare's destination addresses")
	addrs, err := svc.Destinations(ctx)
	if err != nil {
		return o, errors.New("couldn't read the destination addresses: " + err.Error())
	}
	o.Destinations = map[string]Status{}
	for _, a := range addrs {
		st := Unverified
		if a.IsVerified() {
			st = Verified
		}
		o.Destinations[strings.ToLower(a.Email)] = st
	}
	people, err := roster.Directory(ctx, conns)
	if err != nil {
		o.SheetProblem = err.Error()
	}
	o.People = people
	o.Lists = build(raw, o.Destinations, people, o.MembersList)
	return o, nil
}

// build combines the lists with the addresses and the sheet.
func build(raw []cloudflare.MailingList, dests map[string]Status, people []connectors.DirectoryEntry, membersList string) []List {
	names := map[string]string{}
	for _, p := range people {
		names[strings.ToLower(p.Person.Email)] = p.Person.Name()
	}
	var out []List
	for _, l := range raw {
		item := List{MailingList: l, AllMembers: strings.EqualFold(l.Name, membersList), Size: len(strings.Join(l.Members, ", "))}
		for _, email := range l.Members {
			m := Member{Email: email, Status: NotAdded}
			if st, ok := dests[email]; ok {
				m.Status = st
			}
			m.Name, m.OnSheet = names[email]
			if m.Status != Verified {
				item.Unverified++
			}
			if !m.OnSheet && len(people) > 0 {
				item.NotOnSheet++
			}
			item.Rows = append(item.Rows, m)
		}
		sort.SliceStable(item.Rows, func(i, j int) bool { return sortKey(item.Rows[i]) < sortKey(item.Rows[j]) })
		out = append(out, item)
	}
	// The all-members list first, then by address.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].AllMembers != out[j].AllMembers {
			return out[i].AllMembers
		}
		return out[i].Address < out[j].Address
	})
	return out
}

// sortKey sorts members by name, with addresses not on the sheet last.
func sortKey(m Member) string {
	if m.Name == "" {
		return "~" + m.Email
	}
	return strings.ToLower(m.Name)
}

// Find returns the list called name ("photos" or "photos@example.org").
func (o Overview) Find(name string) (List, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	if i := strings.Index(name, "@"); i >= 0 {
		name = name[:i]
	}
	for _, l := range o.Lists {
		if l.Name == name {
			return l, true
		}
	}
	return List{}, false
}

// ListsOf returns the addresses of every list email is on.
func (o Overview) ListsOf(email string) []string {
	var out []string
	for _, l := range o.Lists {
		if l.Has(email) {
			out = append(out, l.Address)
		}
	}
	return out
}

// NameOf is the sheet's name for email, or "".
func (o Overview) NameOf(email string) string {
	for _, p := range o.People {
		if strings.EqualFold(p.Person.Email, email) {
			return p.Person.Name()
		}
	}
	return ""
}

// NotOn returns the people on the sheet who aren't on l, sorted as the
// sheet is (by last name).
func (o Overview) NotOn(l List) []connectors.DirectoryEntry {
	var out []connectors.DirectoryEntry
	for _, p := range o.People {
		if !l.Has(p.Person.Email) {
			out = append(out, p)
		}
	}
	return out
}

// OffSheet returns the members of l who aren't on the membership sheet:
// perhaps former members, or someone whose address on the sheet is
// different. (Role lists like treasurer@ may rightly include people who
// aren't members.)
func (l List) OffSheet() []Member {
	var out []Member
	for _, m := range l.Rows {
		if !m.OnSheet {
			out = append(out, m)
		}
	}
	return out
}

// Emails is every member's address, in the list's order.
func (l List) Emails() []string { return slices.Clone(l.Members) }
