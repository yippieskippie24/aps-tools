# Plan: moving APS email from IONOS to Cloudflare

APS email (the all-members list and the role addresses) is moving from **IONOS** to **Cloudflare
Email Routing** plus a list **Worker** ([decision 0007](../decisions/0007-mailing-lists-in-worker-variables.md)).
This page is the checklist for the switch, planned for **December 2026**. Tick items off as they're done, and record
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

## 1. Before switch day (members won't notice)

- [ ] **List everything IONOS does for the domain.** For every address: is it the **mailing
      list**, a **forward**, an **alias**, or a **real mailbox** someone signs in to? ❓
      Cloudflare only forwards, and can't hold an inbox. Every real mailbox needs a new plan
      (usually: forward to the person's own address) and, if its old mail matters, an export.
- [ ] **Find where the domain's DNS is managed.** ❓ Email Routing needs the domain's DNS on
      Cloudflare. If the nameservers still point at IONOS, moving them is a separate step that
      also affects the website, so do it (and check the website) well before the email switch.
- [ ] **Check whether anyone sends *as* an @example.org address** through IONOS's mail servers. ❓
      If so, the domain's SPF record must keep allowing IONOS after the switch (see step 2).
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
  - [ ] **who may send to news@?** Without a sender allowlist, anyone (and any spammer) can
        reach every member. Confirm the Worker only forwards mail from allowed senders. ❓
  - [ ] **forward messages unchanged**: no subject tag or footer. Changing a message breaks its
        sender's signature (DKIM), and Gmail and Yahoo may then put forwarded mail in spam.
- [ ] **Create the routing rules** (Email → Email Routing → Routing rules):
  - [ ] news@ (and any other group address) → **Send to a Worker** → the list Worker;
  - [ ] each one-person role address → **Forward** to that person (they must be a verified
        destination address too);
  - [ ] the **catch-all** (mail to an address that has no rule): drop it, or forward it to the
        webmaster. Decide which.
- [ ] **Answer decision 0007's open question:** can one message be forwarded to *all* members
      within the free plan's limits? On the test account, send to a list with a realistic number
      of recipients and check the Worker's log says `forwarded to N/N`. ❓
- [ ] **Check from the tool:** `aps-tools cloudflare discover` shows the rules, the Worker and its
      lists, and counts anyone on a list who isn't verified. `aps-tools doctor` should be all
      green.
- [ ] **Pick the day and tell members** what's changing: they'll get list mail from the same
      address, and anyone who hasn't verified needs to click Cloudflare's email now.

## 2. Switch day

- [ ] **The day before:** lower the TTL on the domain's MX records (e.g. to 5 minutes), so the
      change spreads quickly and could be undone quickly.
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
- [ ] **Raise the MX TTL** back to normal (e.g. 1 hour) after a few quiet days.
- [ ] **In aps-tools** (nothing to change; this is what to expect):
  - the member check now reports news@ membership alongside verification;
  - **Follow-ups → Need setting up** lists vetted members who aren't on news@, and onboarding
    them adds them ([decision 0020](../decisions/0020-adding-members-to-mailing-lists.md));
  - new members are added to news@ by onboarding, so there's no subscription email to explain.
- [ ] **Welcome email:** the standard template only mentions Cloudflare. If a one-off IONOS
      version was used during the move, make sure it's gone from the settings folder.
- [ ] **Cancel the IONOS email product**, once nothing depends on it. Check first that it isn't
      bundled with the domain or the website.
- [ ] **Update the docs:** remove the "switch-over is planned" notes in
      [setup/cloudflare.md](../setup/cloudflare.md) and [design.md](../design.md), and record here what
      happened and anything you'd do differently.
