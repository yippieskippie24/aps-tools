package cli

import (
	"errors"
	"os"
	"strings"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/yippieskippie24/aps-tools/internal/activity"
	"github.com/yippieskippie24/aps-tools/internal/check"
	"github.com/yippieskippie24/aps-tools/internal/config"
	"github.com/yippieskippie24/aps-tools/internal/connectors/cloudflare"
	"github.com/yippieskippie24/aps-tools/internal/secrets"
)

// newListChangeCmd is `aps-tools cloudflare add-to-list` (add true) or
// `remove-from-list` (add false): change one member on one mailing list.
// Onboarding adds new members to the all-members list by itself; this is
// for other lists, for fixing one by hand, and for trying it out on a test
// account first. The work is done by the Cloudflare connector
// (listedit.go).
func newListChangeCmd(add bool) *cobra.Command {
	var list string
	var dryRun bool
	use, short, verb := "add-to-list <email>", "Add a member to a mailing list (news@ unless --list says otherwise)", "Add"
	if !add {
		use, short, verb = "remove-from-list <email>", "Remove a member from a mailing list (news@ unless --list says otherwise)", "Remove"
	}
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Long: short + `.

The list's members live in a Text variable on the list Worker (news@ →
LIST_NEWS). The tool shows the change and asks first. Saving a Worker's
settings replaces all of them, so the tool sends every other setting back
exactly as it read it, refuses a Worker that has a Secret (it couldn't be
sent back), and reads everything again afterwards to check. With --dry-run
it only shows the change. Every change is in the activity log.

Needs a Cloudflare token with Workers Scripts: Edit (docs/setup/cloudflare.md).`,
		Example: "  aps-tools cloudflare " + strings.Fields(use)[0] + " alex@example.com --dry-run\n  aps-tools cloudflare " + strings.Fields(use)[0] + " alex@example.com --list photos",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			email, err := check.NormalizeEmail(args[0])
			if err != nil {
				return err
			}
			cfg, err := config.LoadOrEmpty()
			if err != nil {
				return err
			}
			if cfg.Cloudflare.ZoneID == "" {
				return errors.New("Cloudflare isn't connected yet — run: aps-tools setup cloudflare")
			}
			if list == "" {
				list = cfg.Cloudflare.MembersListName()
			}
			c := cloudflare.New(cfg.Cloudflare, secrets.ForConfig(cfg))
			lipgloss.Fprintln(out, dimStyle.Render("Reading the mailing lists… (read-only)"))
			ch, err := c.PlanListChange(cmd.Context(), list, email, add)
			if err != nil {
				return err
			}
			if ch.Nothing {
				lipgloss.Fprintln(out, okStyle.Render("✓ ")+ch.Describe())
				return nil
			}
			lipgloss.Fprintln(out, boldStyle.Render(ch.Describe()))
			lipgloss.Fprintln(out, dimStyle.Render("  "+ch.List.Variable+" on the \""+ch.List.Worker+"\" Worker. Its other settings are kept exactly as they are."))
			if dryRun {
				lipgloss.Fprintln(out, dimStyle.Render("Dry run: nothing was changed."))
				return nil
			}
			if !term.IsTerminal(os.Stdin.Fd()) {
				return errors.New("this asks before changing anything, so run it in a Terminal window (or add --dry-run)")
			}
			goAhead := false
			confirm := huh.NewForm(huh.NewGroup(huh.NewConfirm().
				Title(verb + " " + email + "?").
				Description("This saves the list Worker's settings. It's recorded in the activity log.").
				Affirmative("Go").
				Negative("Cancel").
				Value(&goAhead))).WithTheme(formTheme)
			if err := confirm.RunWithContext(cmd.Context()); err != nil && !errors.Is(err, huh.ErrUserAborted) {
				return err
			}
			if !goAhead {
				lipgloss.Fprintln(out, dimStyle.Render("Cancelled: nothing was changed."))
				return nil
			}
			log, err := activity.Default()
			if err != nil {
				return err
			}
			did, err := c.ApplyListChange(cmd.Context(), ch)
			entry := activity.Entry{Member: email, System: c.Name(), OK: err == nil, What: did}
			if err != nil {
				entry.What = ch.Describe() + ": " + err.Error()
			}
			if lerr := log.Add(entry); lerr != nil {
				lipgloss.Fprintln(out, warnStyle.Render("! ")+"Couldn't write the activity log: "+lerr.Error())
			}
			if err != nil {
				return err
			}
			lipgloss.Fprintln(out, okStyle.Render("✓ ")+did)
			return nil
		},
	}
	cmd.Flags().StringVar(&list, "list", "", "which list, e.g. photos (default: the all-members list)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show the change, and change nothing")
	return cmd
}
