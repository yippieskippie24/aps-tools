# 0021 — Managing the mailing lists from the tool

- **Status:** Accepted
- **Date:** 2026-12-21

## Context
After the switch to Cloudflare, the webmaster wanted to manage the mailing lists (news@,
photos@, board@, …) without the Cloudflare dashboard:
- see every list and who's on it;
- make and delete lists;
- add and remove people on a list;
- see and change one member's lists from their popup.

They also agreed to four extras:
- take someone who has left off every list at once;
- move a member to a new address on every list (the "Changing your email address" email promises
  this);
- spot list members who aren't on the membership sheet;
- undo a change.

Until now the tool could only add or remove one member on one list ([decision
0020](0020-adding-members-to-mailing-lists.md)), and only from the command line (plus onboarding,
for news@).

A list is two things in Cloudflare ([decision 0007](0007-mailing-lists-in-worker-variables.md)):
- a **routing rule** that sends the address to the list Worker;
- a **`LIST_` Text variable** on that Worker, holding the members.

## Decision
**Where the code lives.**
- `internal/connectors/cloudflare/manage.go` does each single Cloudflare change:
  - change many members of one list at once;
  - put a list back exactly as it was (only if it still matches what the tool last saved);
  - make a list: the variable first, then the rule, so it exists before any mail arrives;
  - delete a list: the rule first, so mail stops, then the variable;
  - add or remove a destination address.

  Every change uses the same safe save as decision 0020: read everything fresh, change only the one
  variable, and read it back to check. Each change plans again before acting, so repeating it does
  nothing. A make or delete that stopped half-way finishes when it's tried again.
- `internal/lists` is the shared logic, used by both the app and `aps-tools lists`. It turns a
  request into a **plan**, a list of steps worked out from Cloudflare's current state:
  - add or remove people (anyone new becomes a destination address first);
  - one member's lists (tick boxes);
  - offboarding;
  - a change of address;
  - make, delete and undo a list.

  The plan is shown first, and nothing changes until the webmaster agrees. `Run` makes the steps in
  order and stops at the first one that fails. It records each step in the activity log.

**Undo.** The activity log describes changes in words, which isn't enough to put a list back. So
every change to a list's members is also recorded, with the exact members before and after, in
`list-history.jsonl` next to the settings file. Like the activity log, this file is private
(0600) and never goes in the repository.

Undo reverses the latest change to one list:
- an edit puts back the earlier members;
- a deleted list is made again, with the same members;
- a new list that hasn't changed since is deleted.

Undo **refuses** if the list has changed since (in the app or in the dashboard), so it never
overwrites later work. Undoing an undo redoes the change.

**Safety limits.**
- The all-members list (news@) can't be deleted.
- Deleting a list that still has members means typing its name.
- Offboarding removes a destination address only if the webmaster asks. Even then, the tool refuses
  while the person is still on a list or a routing rule forwards to them.
- A change of address leaves the old destination address alone. Removing it is a separate,
  deliberate step.

**Not on the sheet.** The Mailing lists screen marks members who aren't on the membership sheet. A
"Review people not on the sheet" popup lets the webmaster tick who to take off. Nobody is ticked
for them, because role lists (treasurer@, info@) can rightly include non-members. The opposite
check, vetted members missing from news@, is already in Follow-ups → Need setting up.

**Permissions.** Making and deleting lists means creating and deleting routing rules, so the token
needs **Email Routing Rules: Edit** (it was Read). Changing who's on a list still needs Workers
Scripts: Edit, and destination addresses still need Email Routing Addresses: Edit. If a permission
is missing, the tool names the one it needs.

## Alternatives considered
- **Using the activity log for undo.** It's written for people, and it isn't a reliable record of
  who was on a list.
- **Undo by reversing the plan's own add and remove steps.** That would act on what was planned
  rather than on what was saved. The history records the members each save actually wrote.
- **Letting the sender control the list (who may post).** That needs changes to the Worker's code
  and is left for later.
- **Renaming lists.** Make a new list, move the people, then delete the old one. It's rare enough
  not to need its own feature.

## Consequences
- The Cloudflare token gains one more Edit permission (routing rules). With it, the tool could in
  principle change any routing rule. The code only ever makes a rule for a new list, and only
  deletes the rule of a list being deleted.
- The list history grows by one line per change. It's small; delete it if you ever want to, and
  undo then has nothing to go back to.
- The app's home menu gains "Mailing lists" at 5, so Activity log, Test connections, Help and Quit
  move to 6 to 9.
