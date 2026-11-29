# 0020 — Adding members to mailing lists by editing the list Worker's settings

- **Status:** Accepted
- **Date:** 2026-11-29

## Context
Each mailing list's members are a Text variable on the list Worker (news@ → `LIST_NEWS`; see
[0007](0007-mailing-lists-in-worker-variables.md)). Onboarding added a new member's destination
address, but putting them on `LIST_NEWS` was still done by hand in the dashboard. The webmaster
asked for it to be automated.

Cloudflare has no "change one variable" call. Saving a Worker's settings (`PATCH …/settings`)
replaces **all** of its bindings at once: every variable, secret, KV namespace and so on. Anything
left out is removed. A Secret's value can't be read back, so it can't be sent back either.

## Decision
`internal/connectors/cloudflare/listedit.go` changes one list, safely:
1. **Plan** (read-only): read the lists fresh. Refuse if the list doesn't exist, isn't defined on
   the Worker, or is a Secret. If they're already on it (or, when removing, already off it), there's
   nothing to do. Otherwise work out the new value: the parsed members plus (or minus) theirs,
   separated by ", ". Refuse if that's over about 5,000 characters, Cloudflare's per-variable
   limit.
2. **Save:** read the Worker's bindings exactly as Cloudflare sends them. Send every binding back
   byte for byte, except the one `LIST_` variable, whose `text` alone changes. **Refuse any Worker
   that has a Secret**, because saving would lose it.
3. **Check:** read the bindings again. Each one must still be there with the same type (and the
   same value, for Text variables), with nothing extra. Any difference is reported, naming the
   setting, with a pointer to the Worker's Variables and Secrets page.

The plan is made again just before saving, so a repeat changes nothing.

Onboarding's Cloudflare step now does both parts: the destination address (if missing), then the
all-members list (if they're not on it). The plan shows each part. If the address is added but the
list change fails, the step fails and says so. Running onboarding again only does what's still
missing. Before the APS list Worker exists (it arrives with the December switch-over), there's no
list to change, so that part is simply left out.

`aps-tools cloudflare add-to-list` and `remove-from-list` (with `--list` and `--dry-run`) change
one member on any list. They're for fixing a list by hand, for the other lists, and for trying it
on the **test account first**: a separate settings folder (`XDG_CONFIG_HOME`), with the test
token in 1Password.

The token needs **Workers Scripts: Edit** ([setup guide](../setup/cloudflare.md)).

## Alternatives considered
- **`inherit` bindings** (which keep a secret without resending it). Cloudflare documents these for
  the script upload endpoints. It's not clear the settings endpoint honours them, and the list
  Worker has no secrets, so refusing is simpler and can't lose anything.
- **Uploading the Worker again with `keep_bindings`.** That needs the Worker's code too, which
  is a much bigger change to get wrong.
- **Moving the lists to KV storage** (one key per member). Safer to edit, but less visible to a
  non-technical successor, and the lists are small. Still an option if they outgrow variables.

## Consequences
- The variable is rewritten in a tidy form: lower-case, no duplicates, separated by ", ". The
  Worker reads it the same way.
- If the list Worker ever gains a Secret, adding members goes back to being done by hand (the tool
  says why), until this is revisited.
- Saving deploys the Worker's settings, which Cloudflare records as a new version.
