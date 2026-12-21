# Plan: moving APS email from IONOS to Cloudflare

> **Done: the switch-over happened in December 2026.** APS email now runs on Cloudflare. This page
> is kept as a record of how it was done. Unticked items in "Afterwards" may still need doing.

APS email (the all-members list and the role addresses) moved from **IONOS** to **Cloudflare
Email Routing** plus a list **Worker** ([decision 0007](../decisions/0007-mailing-lists-in-worker-variables.md)).
This page was the checklist for the switch. Tick items off as they're done, and record
anything learned here, so a future webmaster can see how it was done.

Addresses below use `example.org`. The real domain, addresses and account names are in your
Cloudflare and IONOS accounts, not in this repository.

> **Open questions** are marked ❓. Answer them before switch day and write the answers here, in
> general terms (e.g. "two role addresses are real mailboxes"), never real addresses.

## How it fits together

| | Before (IONOS) | After (Cloudflare) |
|---|---|---|
| Who receives the domain's mail | IONOS (the domain's **MX** records point there) | Cloudflare Email Routing (Cloudflare's MX records) |
| All-members list (news@) | An IONOS mailing list; members confirm a subscription email from IONOS | A routing rule sends news@ to the list Worker, which forwards to everyone in `LIST_NEWS` |
| Members confirm by | Clicking IONOS's subscription email | Clicking Cloudflare's **verification** email (a destination address) |
| Role addresses (treasurer@, …) | IONOS forwards or mailboxes ❓ | Routing rules: one person → **forward**; several → the Worker and a `LIST_` variable |
| Sending as an @example.org address | Possibly through IONOS ❓ | Cloudflare can't send mail. Members' emails are sent from the webmaster's own mailbox, as today |

A member gets list mail after the switch only if they're **a destination address, verified, and
on `LIST_NEWS`**. The member check (`aps-tools check`, the Members screen) reports all three.

## What we found (November 2026)

Read from Cloudflare (zone details and DNS records), so these are facts, not guesses:
- **DNS is already on Cloudflare.** The domain's nameservers were moved there from IONOS's.
  IONOS is still the domain's **registrar**, which has nothing to do with email: keep that
  (or move it deliberately), even after IONOS email is cancelled.
- **Mail still goes to IONOS:** two MX records point at IONOS's mail servers. Their TTL is
  Cloudflare's "Auto" (5 minutes), so there's no need to lower it before the switch.
- **SPF** allows only IONOS to send as the domain.
- **Jira sends as the domain** (its service desk notifications): it has two DKIM records and a
  bounce record pointing at Atlassian. Leave those alone. They don't depend on IONOS or on
  Email Routing.
- There's an **autodiscover** record pointing at IONOS. Mail apps use it to set up IONOS
  mailboxes, but IONOS has none (below), so it's a leftover. Remove it once IONOS email is gone.
- **No DMARC record.** Not needed for the switch; worth adding afterwards, starting with
  `p=none` (see step 3).
- The website and photo site are hosted elsewhere, not at IONOS, so the switch doesn't touch
  them.
- **Email Routing is off** for the domain.

Read from the IONOS email pages (read-only):
- **No mailboxes.** Nobody signs in to an IONOS inbox, so there's no stored mail to move.
- **One mailing list, news@**, with about 50 subscribers. **Any subscriber may post** (not only
  the moderator), and posts aren't held for approval. It's well used: over 1,300 messages so far.
- **45 forwards**, of two kinds:
  - **39 personal addresses**, one per member (first name + last name @ the domain), each
    forwarding to that member's own email address;
  - **6 role addresses**: info@ (2 recipients), membership@ (3), photos@ (2), prints@ (2),
    requests@ (2) and treasurer@ (1).

What that means in Cloudflare:
- news@ → the list Worker, with `LIST_NEWS` filled from the IONOS subscribers. **The Worker must
  accept posts from anyone on the list**, as IONOS does today, and refuse everyone else ❓
  (check the tested Worker's code).
- A Cloudflare forward rule sends to **one** address. So the role addresses with several
  recipients (info@, membership@, photos@, prints@, requests@) go to the list Worker with their
  own `LIST_` variable. treasurer@ is a plain forward.
- **The personal addresses are not moving.** They were introduced along with an earlier Google
  Workspace setup, but members didn't use them, and having two addresses confused people. New
  members don't get one. After the switch, mail to them falls to the catch-all (step 1 decides
  drop or webmaster). Members only need their **own** address on the Cloudflare lists.
- So **news@ must list each member's own address**. If anyone subscribed to the IONOS list with
  their personal @ address, use their real address instead in `LIST_NEWS`.

### Who's ready (checked 29 November 2026)

The IONOS news@ subscribers compared with Cloudflare's destination addresses and the membership
sheet (counts only; the names are in the tool, not here):

| Group | Count | What it means |
|---|---|---|
| On the sheet, vetted, **verified** with Cloudflare | 26 | Ready: they go into `LIST_NEWS` |
| On the sheet, vetted, **not yet verified** | 7 | Need to click Cloudflare's email (Follow-ups) |
| On the sheet, but "App vetted" not marked | 2 | Verified; the membership chair should confirm them |
| **Not on the sheet**, not in Cloudflare | 13 | Likely former members, or a different address on the sheet: decide one by one |
| **Not on the sheet**, but verified | 2 | Probably a different address on the sheet: check |
| One of the above is a personal @ address | 1 | The member is also subscribed with their own address: drop it |
| On the sheet but **not subscribed** to IONOS | 7 | Include them (onboarding adds them to news@): several are recent members |

**Role addresses** (checked 29 November 2026): every recipient is verified with Cloudflare, except
one prints@ recipient who is no longer a member. Decision: prints@ goes to a current, verified
member instead. One person receives five of the six role addresses.

The names and addresses behind these decisions are kept privately, in `switchover-notes.md` in
the aps-tools settings folder (next to `config.toml`), not in this repository.

The sheet is the source of truth: `LIST_NEWS` should end up as every vetted member's own address.
Anyone subscribed to IONOS who isn't on the sheet is a question for the membership chair, not
something to copy across automatically.

## 1. Before switch day (members won't notice)

- [x] **List everything IONOS does for the domain.** Done (see above): one list, 45 forwards, no
      mailboxes.
- [x] **Find where the domain's DNS is managed.** On Cloudflare already (see above).
- [ ] **Check whether anyone sends *as* an @example.org address** through IONOS's mail servers. ❓
      If so, the domain's SPF record must keep allowing IONOS after the switch (see step 2).
- [x] **Remind yourself in every onboarding plan:** an `[[onboarding.by_hand]]` step in the
      settings file shows "add them to the IONOS list" as a □ step
      ([how](../onboarding-process.md#onboarding-with-the-tool)). Delete it after the switch.
- [ ] **Until the switch, add each new member to the IONOS news@ list by hand** (IONOS → Email →
      the news@ mailing list → Manage members → Add members). aps-tools doesn't do this, and the
      IONOS confirmation email in the welcome email only arrives once they're added. In the
      29 November check, several recently vetted members weren't on the IONOS list, so they
      weren't getting APS email.
- [ ] **Get members verified with Cloudflare.** Anyone who hasn't clicked Cloudflare's
      verification email on switch day stops getting list mail. In the app: **Follow-ups →
      Haven't verified their email**, re-send to them, then send **one** Verify your email
      reminder (in Bcc). Repeat a week or so later.
- [ ] **Create the list Worker on the APS account**, copied from the design tested on the test
      account:
  - [ ] the Worker's code;
  - [ ] a **Text** (not Secret) variable for each list: `LIST_NEWS`, plus any other group
        addresses ([how lists work](../setup/cloudflare.md#how-the-mailing-lists-work));
  - [ ] **fill `LIST_NEWS`** from the IONOS subscriber export, cross-checked against the
        membership sheet. The IONOS list may include people who aren't on the sheet (e.g.
        honorary members): decide case by case;
  - [ ] **who may send to news@?** Today any subscriber may post. Without a sender allowlist,
        anyone (and any spammer) could reach every member. Confirm the Worker forwards only mail
        from addresses on the list. ❓
  - [ ] **forward messages unchanged**: no subject tag or footer. Changing a message breaks its
        sender's signature (DKIM), and Gmail and Yahoo may then put forwarded mail in spam.
- [ ] **Create the routing rules** (Email → Email Routing → Routing rules):
  - [ ] news@ (and any other group address) → **Send to a Worker** → the list Worker;
  - [ ] the role addresses with several recipients → the list Worker, each with its own `LIST_`
        variable;
  - [ ] treasurer@ → **Forward** to that person (they must be a verified destination address
        too). The personal addresses get no rules;
  - [ ] the **catch-all** (mail to an address that has no rule, which now includes the old
        personal addresses): drop it, or forward it to the webmaster. Decide which. Forwarding
        for the first few months shows whether anyone still writes to the old addresses.
- [ ] **Answer decision 0007's open question:** can one message be forwarded to *all* members
      within the free plan's limits? On the test account, send to a list with a realistic number
      of recipients and check the Worker's log says `forwarded to N/N`. ❓
- [ ] **Check from the tool:** `aps-tools cloudflare discover` shows the rules, the Worker and its
      lists, and counts anyone on a list who isn't verified. `aps-tools doctor` should be all
      green.
- [ ] **Pick the day and tell members** what's changing: they'll get list mail from the same
      address, and anyone who hasn't verified needs to click Cloudflare's email now.

## 2. Switch day

- [ ] **Note down the current MX and SPF records** (DNS → Records), for rolling back. Their TTL
      is already 5 minutes ("Auto"), so a change spreads quickly and can be undone quickly.
- [ ] **Turn on Email Routing for the domain** (Email → Email Routing → Enable). Cloudflare offers
      to replace the existing MX records (IONOS's) with its own and to add an SPF record. Accept,
      but check the **SPF** record afterwards: a domain must have **only one** SPF record. If
      anything still sends as @example.org through IONOS, it needs to allow both, e.g.
      `v=spf1 include:_spf.mx.cloudflare.net include:<IONOS's SPF include> ~all`. ❓
- [ ] **Test straight away:**
  - [ ] send to news@ from an allowed sender: it arrives for a few members you can ask, and the
        Worker's log says `forwarded to N/N`;
  - [ ] send to news@ from an address that **isn't** allowed: it's refused;
  - [ ] send to each role address: it reaches the right person;
  - [ ] send to a made-up address: the catch-all does what you decided.
- [ ] **If something's badly wrong:** put IONOS's MX records back (Email Routing → Settings →
      disable, then restore the old MX records). With the low TTL, mail returns to IONOS within
      minutes. Keep a copy of the old MX and SPF records for this.

## 3. Afterwards

- [ ] **Turn off the IONOS mailing list** once list mail is arriving through Cloudflare, so nobody
      gets everything twice. Tell members it's done.
- [x] **Remove IONOS from SPF** and the IONOS **autodiscover** record, once nothing sends or
      reads mail through IONOS any more. Done by 21 December 2026: SPF lists only Cloudflare,
      and the `autodiscover` CNAME (to IONOS's `adsredir.1and1.info`, proxied) was deleted. To
      undo, add that CNAME back in DNS → Records.
- [x] **Add a DMARC record** (`_dmarc`, `v=DMARC1; p=none; rua=mailto:<an address you read>`)
      to start seeing reports about mail sent as the domain. Tighten it later.
      Done 21 December 2026 by turning on Cloudflare's **DMARC Management** (Email → DMARC
      Management). It added a `p=none` record whose reports go to Cloudflare, so there's no
      mailbox to watch: read them on that page. Before tightening the policy, check there that
      the Jira help desk's mail (sent via Atlassian) passes, since SPF doesn't list Atlassian.
- [ ] **In aps-tools** (nothing to change; this is what to expect):
  - the member check now reports news@ membership alongside verification;
  - **Follow-ups → Need setting up** lists vetted members who aren't on news@, and onboarding
    them adds them ([decision 0020](../decisions/0020-adding-members-to-mailing-lists.md));
  - new members are added to news@ by onboarding, so there's no subscription email to explain.
- [x] **Delete the IONOS `[[onboarding.by_hand]]` step** from the settings file.
- [x] **Welcome email:** during the move it also asks new members to confirm the IONOS list.
      Put the standard version back (saved beside it as `welcome-email.standard.md` in the
      settings folder).
- [x] **Verify your email:** during the move it explains why members who already get APS email
      must still click Cloudflare's link. Put the normal version back (it was saved beside it as
      `verify-email-email.standard.md` in the settings folder).
      Done December 2026: both standard versions are back in use. The move-era versions are
      kept beside them as `welcome-email.transition.md` and `verify-email-email.transition.md`,
      which the tool ignores.
- [ ] **Cancel the IONOS email product**, once nothing depends on it. Check first that it isn't
      bundled with the domain or the website.
- [ ] **Update the docs:** remove the "switch-over is planned" notes in
      [setup/cloudflare.md](../setup/cloudflare.md) and [design.md](../design.md), and record here what
      happened and anything you'd do differently. The notes were removed in December 2026;
      what happened, and any lessons, are still to be written here.
