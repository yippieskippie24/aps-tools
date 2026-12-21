package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/yippieskippie24/aps-tools/internal/activity"
	"github.com/yippieskippie24/aps-tools/internal/config"
	"github.com/yippieskippie24/aps-tools/internal/connectors"
	"github.com/yippieskippie24/aps-tools/internal/lists"
	"github.com/yippieskippie24/aps-tools/internal/secrets"
)

// newListsCmd is `aps-tools lists`: the same mailing-list management as
// the app's Mailing lists screen, from the command line. Each change is
// planned by internal/lists, shown, and made only after you agree (or
// never, with --dry-run).
func newListsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "lists",
		Short: "Show and change the mailing lists (news@, photos@, …)",
		Long: `With no sub-command, shows every mailing list and how many are on it.

Every change shows its plan first and asks before doing anything; add
--dry-run to only see the plan. Changes are recorded in the activity log
and in the list history (list-history.jsonl next to the settings file), so
"aps-tools lists undo <list>" can put a list back.

Making and deleting lists needs a Cloudflare token with Email Routing Rules:
Edit; changing who's on a list needs Workers Scripts: Edit
(docs/setup/cloudflare.md).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ov, err := loadLists(cmd)
			if err != nil {
				return err
			}
			printOverview(cmd.OutOrStdout(), ov)
			return nil
		},
	}
	var dryRun bool
	cmd.PersistentFlags().BoolVar(&dryRun, "dry-run", false, "show the plan, and change nothing")

	show := &cobra.Command{
		Use:     "show <list>",
		Short:   "Show who's on a list, and whether mail reaches them (read-only)",
		Example: "  aps-tools lists show news",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ov, err := loadLists(cmd)
			if err != nil {
				return err
			}
			l, ok := ov.Find(args[0])
			if !ok {
				return fmt.Errorf("there's no %s mailing list (run: aps-tools lists)", args[0])
			}
			printList(cmd.OutOrStdout(), l, ov)
			return nil
		},
	}
	member := &cobra.Command{
		Use:     "member <email>",
		Short:   "Show which lists someone is on (read-only)",
		Example: "  aps-tools lists member alex@example.com",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ov, err := loadLists(cmd)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			on := ov.ListsOf(args[0])
			if len(on) == 0 {
				lipgloss.Fprintln(out, args[0]+" isn't on any mailing list.")
				return nil
			}
			lipgloss.Fprintln(out, boldStyle.Render(args[0])+" is on: "+strings.Join(on, ", "))
			return nil
		},
	}

	add := planCmd("add <list> <email>...", "Add people to a list (anyone new is added as a destination address first)",
		"  aps-tools lists add photos alex@example.com sam@example.com", 2, &dryRun,
		func(c planCtx) (lists.Plan, error) {
			return lists.PlanMembers(c.ctx, c.svc, c.args[0], c.args[1:], nil)
		})
	remove := planCmd("remove <list> <email>...", "Take people off a list",
		"  aps-tools lists remove photos alex@example.com", 2, &dryRun,
		func(c planCtx) (lists.Plan, error) {
			return lists.PlanMembers(c.ctx, c.svc, c.args[0], nil, c.args[1:])
		})
	create := planCmd("create <name>", "Make a new, empty list, e.g. photo-walks@",
		"  aps-tools lists create photo-walks --dry-run", 1, &dryRun,
		func(c planCtx) (lists.Plan, error) { return lists.PlanCreate(c.ctx, c.svc, c.args[0], nil) })
	del := planCmd("delete <name>", "Delete a list (not the all-members list); Undo can make it again",
		"  aps-tools lists delete photo-walks", 1, &dryRun,
		func(c planCtx) (lists.Plan, error) { return lists.PlanDelete(c.ctx, c.svc, c.args[0]) })
	undo := planCmd("undo <list>", "Undo the last change the tool made to a list (if nobody has changed it since)",
		"  aps-tools lists undo photos", 1, &dryRun,
		func(c planCtx) (lists.Plan, error) {
			ov, err := lists.Load(c.ctx, c.conns)
			if err != nil {
				return lists.Plan{}, err
			}
			l, ok := ov.Find(c.args[0])
			address := c.args[0]
			if ok {
				address = l.Address
			} else if !strings.Contains(address, "@") {
				address += "@" + ov.Domain
			}
			return lists.PlanUndo(c.ctx, c.svc, c.hist, address)
		})
	var removeAddress bool
	offboard := planCmd("offboard <email>", "Take someone who has left APS off every list",
		"  aps-tools lists offboard alex@example.com --remove-address", 1, &dryRun,
		func(c planCtx) (lists.Plan, error) { return lists.PlanOffboard(c.ctx, c.svc, c.args[0], removeAddress) })
	offboard.Flags().BoolVar(&removeAddress, "remove-address", false, "also remove their Cloudflare destination address")
	change := planCmd("change-address <old-email> <new-email>", "Move someone to a new address on every list they're on",
		"  aps-tools lists change-address alex@example.com alex@example.net", 2, &dryRun,
		func(c planCtx) (lists.Plan, error) {
			return lists.PlanAddressChange(c.ctx, c.svc, c.args[0], c.args[1])
		})
	change.Args = cobra.ExactArgs(2)

	cmd.AddCommand(show, member, add, remove, create, del, undo, offboard, change)
	return cmd
}

// planCtx is what a plan-making sub-command gets.
type planCtx struct {
	ctx   context.Context
	args  []string
	svc   lists.Service
	conns []connectors.Connector
	hist  *lists.History
}

// planCmd builds a sub-command that makes a plan, shows it, asks, and
// runs it.
func planCmd(use, short, example string, minArgs int, dryRun *bool, build func(planCtx) (lists.Plan, error)) *cobra.Command {
	return &cobra.Command{
		Use:     use,
		Short:   short,
		Example: example,
		Args:    cobra.MinimumNArgs(minArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			cfg, err := config.LoadOrEmpty()
			if err != nil {
				return err
			}
			conns := connectors.All(cfg, secrets.ForConfig(cfg))
			svc, err := lists.Find(conns)
			if err != nil {
				return err
			}
			log, err := activity.Default()
			if err != nil {
				return err
			}
			hist := lists.HistoryNextTo(log.Path())
			lipgloss.Fprintln(out, dimStyle.Render("Reading the mailing lists… (read-only)"))
			plan, err := build(planCtx{ctx: cmd.Context(), args: args, svc: svc, conns: conns, hist: hist})
			if err != nil {
				return err
			}
			printListPlan(out, plan)
			if plan.Changes() == 0 {
				return nil
			}
			if *dryRun {
				lipgloss.Fprintln(out, dimStyle.Render("Dry run: nothing was changed."))
				return nil
			}
			if !term.IsTerminal(os.Stdin.Fd()) {
				return errors.New("this asks before changing anything, so run it in a Terminal window (or add --dry-run)")
			}
			if ok, err := confirmPlan(cmd, plan); err != nil || !ok {
				if err == nil {
					lipgloss.Fprintln(out, dimStyle.Render("Cancelled: nothing was changed."))
				}
				return err
			}
			runErr := lists.Run(cmd.Context(), svc, &plan, log, hist)
			for _, s := range plan.Steps {
				switch s.Outcome {
				case lists.Succeeded:
					lipgloss.Fprintln(out, okStyle.Render("✓ ")+s.Result)
				case lists.Failed:
					lipgloss.Fprintln(out, failStyle.Render("✗ ")+s.Text+": "+s.Result)
				case lists.Skipped:
					lipgloss.Fprintln(out, dimStyle.Render("– "+s.Text+" (not tried)"))
				}
			}
			if runErr != nil {
				return errSilent
			}
			return nil
		},
	}
}

// confirmPlan asks before making a plan: yes or no, or typing the list's
// name for a plan that needs it.
func confirmPlan(cmd *cobra.Command, p lists.Plan) (bool, error) {
	if p.Confirm != "" {
		typed := ""
		form := huh.NewForm(huh.NewGroup(huh.NewInput().
			Title("Type " + p.Confirm + " to confirm").
			Value(&typed))).WithTheme(formTheme)
		if err := form.RunWithContext(cmd.Context()); err != nil {
			if errors.Is(err, huh.ErrUserAborted) {
				return false, nil
			}
			return false, err
		}
		return strings.EqualFold(strings.TrimSpace(typed), p.Confirm), nil
	}
	goAhead := false
	form := huh.NewForm(huh.NewGroup(huh.NewConfirm().
		Title(fmt.Sprintf("Make %d change(s)?", p.Changes())).
		Description("Each is recorded in the activity log, and changes to a list can be undone.").
		Affirmative("Go").
		Negative("Cancel").
		Value(&goAhead))).WithTheme(formTheme)
	if err := form.RunWithContext(cmd.Context()); err != nil && !errors.Is(err, huh.ErrUserAborted) {
		return false, err
	}
	return goAhead, nil
}

// loadLists reads the lists, Cloudflare's addresses and the sheet.
func loadLists(cmd *cobra.Command) (lists.Overview, error) {
	cfg, err := config.LoadOrEmpty()
	if err != nil {
		return lists.Overview{}, err
	}
	lipgloss.Fprintln(cmd.OutOrStdout(), dimStyle.Render("Reading the mailing lists… (read-only)"))
	return lists.Load(cmd.Context(), connectors.All(cfg, secrets.ForConfig(cfg)))
}

// printOverview prints every list, one line each.
func printOverview(out io.Writer, ov lists.Overview) {
	if ov.SheetProblem != "" {
		lipgloss.Fprintln(out, warnStyle.Render("! ")+"Names aren't shown: "+ov.SheetProblem)
	}
	if len(ov.Lists) == 0 {
		lipgloss.Fprintln(out, "No mailing lists yet (make one: aps-tools lists create <name>).")
		return
	}
	for _, l := range ov.Lists {
		line := fmt.Sprintf("%-32s %3d on it", l.Address, len(l.Members))
		if l.AllMembers {
			line += dimStyle.Render("  (all members)")
		}
		if l.Unverified > 0 {
			line += warnStyle.Render(fmt.Sprintf("  %d won't get mail yet", l.Unverified))
		}
		if l.NotOnSheet > 0 && ov.SheetProblem == "" {
			line += dimStyle.Render(fmt.Sprintf("  %d not on the sheet", l.NotOnSheet))
		}
		if p := l.Problem(); p != "" {
			line += failStyle.Render("  " + p)
		}
		lipgloss.Fprintln(out, line)
	}
	lipgloss.Fprintln(out, dimStyle.Render("See who's on one: aps-tools lists show <list>"))
}

// printList prints one list's members.
func printList(out io.Writer, l lists.List, ov lists.Overview) {
	lipgloss.Fprintln(out, boldStyle.Render(l.Address)+dimStyle.Render(fmt.Sprintf("  %s on %q, %d of about 5,000 characters", l.Variable, l.Worker, l.Size)))
	if len(l.Rows) == 0 {
		lipgloss.Fprintln(out, "Nobody is on it yet.")
		return
	}
	for _, m := range l.Rows {
		icon := okStyle.Render("✓")
		switch m.Status {
		case lists.Unverified:
			icon = warnStyle.Render("…")
		case lists.NotAdded:
			icon = failStyle.Render("✗")
		}
		line := icon + " " + m.Who()
		if m.Status != lists.Verified {
			line += warnStyle.Render("  " + m.Status.String())
		}
		if !m.OnSheet && ov.SheetProblem == "" {
			line += dimStyle.Render("  not on the sheet")
		}
		lipgloss.Fprintln(out, line)
	}
}

// printListPlan prints a list plan before it's made.
func printListPlan(out io.Writer, p lists.Plan) {
	lipgloss.Fprintln(out, boldStyle.Render(p.Title))
	if p.Changes() == 0 {
		lipgloss.Fprintln(out, okStyle.Render("✓ ")+"Nothing to change.")
	}
	for _, s := range p.Steps {
		lipgloss.Fprintln(out, "  → "+s.Text)
	}
	for _, n := range p.Notes {
		lipgloss.Fprintln(out, dimStyle.Render("  · "+n))
	}
}
