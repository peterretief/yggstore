# A standby for people's mailboxes

When the machine a mailbox lives on is down (the desktop for the admin's
own mailbox, a box for its people's), its owner can still read, sort and
send mail: a standby on another machine, in another place, keeps the same
mailbox up to date and takes over through the relay, with nothing changed
on phones or in Outlook. When the machine comes back, both catch up from
the mailbox's log.

First case: the admin's mailbox (on the desktop) and Kath's (on
localbox-004), both on the home line, with the standby on localbox-006 at
Saldana.

## What is there already

- Every message that comes in is written to its mailbox's log on the web
  nodes (docs/mail-anywhere.md, step 2), and localbox-006 already keeps a
  copy of every log.
- The desktop notes every change made to the admin's mailbox (read, moved,
  deleted) in the log, and applies changes made elsewhere: a second copy of
  the mailbox was rebuilt from the log with nothing missing.
- The relay passes phones and Outlook to the machine a name belongs to
  (mail.withcare.co.za to the desktop, mail.ngoacademy.co.za to 004), and
  can fail over to a backup server (as for the sign modems).
- If no web node takes a message, the yggstore-mail Worker holds it for
  seven days.

## What is to be built

1. **Boxes note their people's changes.** A box's mailboxes get mail from
   the log already, but changes made on the box (Outlook, webmail) don't go
   to it yet. The hub keeps each person's mailbox in step with its log, as
   the dashboard does for its own.
2. **The standby** (`yggstore mail standby` on localbox-006): for each
   mailbox it is given (the mailbox's key, and where its password comes
   from) it keeps a copy in step with the log, and serves it over IMAP and
   SMTP with TLS to the relay, as the owner's machine does. The password is
   the same as on the owner's machine: a box's person's password check is
   copied from their box (and kept when the box is down); the admin's phone
   password is copied by hand.
3. **One name on two machines.** A public name (mail.withcare.co.za) may
   be given to a machine and its standby, so each has its own Let's Encrypt
   certificate for it.
4. **The relay fails over.** Each mail name's backend gets the standby as
   a backup server: used only while the owner's machine doesn't answer its
   health check.
5. **Mail arrives during an outage.** Today the Worker holds mail while the
   home line is down; the standby only sees it when the line is back. A
   mail-only way in for localbox-006 (its own tunnel name, which the Worker
   tries after the others) lets mail reach it, without it serving the
   websites.
6. **Sending from the standby.** localbox-006 already relays outgoing mail;
   its senders list needs the owners' addresses.

## Built so far

Steps 1, 2, 3, 4 and 6 are built, and running for the first case since
2026-12-21: localbox-004's hub runs with `-mail-log`; localbox-006 runs the
standby (its own service, at low priority, IMAP on 1993 and SMTP on 1465
and 1587 of its Yggdrasil address, which its firewall opens to the relay
only); the relay has it as the backup server for both names on 993, 465
and 587. Drilled on 2026-12-21/22 by blocking the relay's path to the
main machine's mail ports (an ip6tables rule on the relay, so nothing on
the machines themselves stops): within about a minute the relay used the
standby; sign-in, reading, a flag and sending worked through it, a real
mail program signed in to it with its own password, and both copies
matched afterwards.

- `yggstore hub -mail-log` keeps the box's people's mailboxes in step with
  their logs.
- `yggstore mail standby -config FILE` runs the standby. Its file lists
  each mailbox: its folder, its key, the user names its owner signs in
  with, the addresses it may send from, and either a password file (the
  admin's own: their phone's) or the box and person whose password the web
  node's sign-in store has (`light`).
- `yggstore ca public also NAME BOX` gives a name to a standby as well.
- A web node's `-mail-out` senders may list several nodes for an address,
  separated by commas.

Both look for changes every 2 minutes (`-mail-log-every`, and `every` in
the standby's file): a standby needn't be quicker, and the group's
machines are spared. A standby's first copy of a big mailbox is best made
by copying the mailbox folder from its machine (with its `.yggstore`
notes, so it carries on from the same place in the log) rather than
rebuilt message by message from the group's storage.

A copy made that way also carries the mailbox's UIDVALIDITY, the number a
mail program uses to know the message numbers it has seen still mean the
same messages. The standby numbers new messages in the order they reach
it, not the main machine's order, so sharing it went wrong: after the
drill, Microsoft's service behind Kath's Outlook app asked the main
machine for the standby's numbers and showed "no content". The standby
now gives each copy its own UIDVALIDITY, once, when it starts (noted in
the copy's `.yggstore/standby-numbers`). A mail program that is moved to
the standby, or back, then sees a new mailbox and reads it afresh: slower
once, but never the wrong message.

During an outage the standby lets its owners read every message it has,
file and flag them, and send (the copy for Sent stays on the standby until
the group can take it). Emptying Trash needs the group's storage, most of
which is at home: it waits until then.

Step 5 is the hard one. The Worker hands mail to a web node, which keeps
it in the group's storage for the mailbox's machine; with the home line
down, most of that storage is out of reach too. For new mail to reach the
standby then, a web node must be able to keep a message for a while on its
own (sealed, in the log itself) and put it in the group's storage later.
Until that is built, mail that arrives during an outage is held by the
Worker (seven days) and comes in when the line is back.

## The trade-off

The standby holds a copy of each mailbox's key, so whoever controls
localbox-006 could read those mailboxes. It is chosen because it is in a
different place, on a different line, and is the group's own machine.

## Testing

Each step on its own; then a drill: stop the desktop's dashboard and 004's
hub (after hours), read and send from the phone and from Outlook through
the relay, make changes, start them again, and check that both copies
agree. Kath's Outlook is tried on Windows before she relies on it.
