# Redundancy: no one place stops the sites or the mail

Status: design, 2026-12-11. Written after localmail (Tim's office) went
off the internet on 10 Dec and took mail for messagemate.co.za,
diode.co.za and nix64bit.com with it.

## The rule

Any one **place** can go dark (a power cut, a fibre fault, a dead
router, a stolen box) and nobody notices:

- every website still opens;
- mail still comes in, is stored, and can be read and answered;
- nothing is lost, and nothing has to be done by hand to recover.

A place is a building with its own power and internet line, not a
machine. Two boxes on one fibre line are one place. This tightens
"always on" ("no single box is anyone's only way in")
from boxes to places.

## Where we are (11 Dec 2026)

| Part | Runs at | One place stops it? |
|---|---|---|
| DNS, tunnel, Email Routing, mail Worker | Cloudflare | No (accepted outside dependency) |
| Incoming mail when no web node answers | Worker holds it 7 days (since 11 Dec) | No |
| Websites (group-sites tunnel) | desktop + localbox-004, **both at home** | **Yes: home line** |
| Mail intake (`-mail-in`) | desktop + localbox-004, **both at home** | **Yes: home line** (now held, not lost) |
| Outgoing mail (`-mail-out`) | desktop only | **Yes: the desktop** |
| Who may send as which address | `senders` in the desktop's mail-out.json | **Yes: one file on one machine** |
| Stored mail and files (6+4 parts) | spread per machine, not per place | **Yes for reading**: home holds 3 of the 6 machines that store |
| Reading mail (Thunderbird, webmail) | the mailbox owner's own node or box | **Yes: that one node** |
| Mail for messagemate.co.za, info@/demo@ nix64bit, other diode@ | localmail's Postfix/Dovecot/MySQL | **Yes: localmail** (down now) |

Places we have: **home** (desktop and its containers, localbox-004,
localbox-005), **Saldana** (localbox-006), **Tim's office** (localmail), **Alexander's**
(localbox-003). (The relay VPS in a data centre is a place too, but
the design doesn't lean on it.)

## The design

### 1. Web nodes in three places, all alike

A web node serves the sites, takes mail in and sends mail out. All
three, always together, with the same settings:

    yggstore serve ... -web 127.0.0.1:8480 \
      -web-tunnel ~/.yggstore/group-sites.token \
      -mail-in ~/.yggstore/mail-in.token \
      -mail-out ~/.yggstore/mail-out.json

At least one web node in each of three places, all members' own boxes:
**home** (desktop, localbox-004), **Saldana** (localbox-006) and
**Alexander's** (localbox-003), with **Tim's office** (localmail) a fourth
once it's back. The tunnel sends each visitor and each message to
whichever is up.

No one service is leaned on. The relay VPS (relay.withcare.co.za) is not
part of this: it stays what it is, the sign modems' fixed address. It
could be added later as one more web node among equals, never as the one
that holds things up.

The web-node files are secrets shared by all web nodes (the tunnel
token, the mail-in token, the sending password). Before a box that isn't
Peter's becomes a web node, give each web node its own tunnel connector
token and its own mail-in token, so one can be withdrawn without
touching the others.

**A new web node must catch up from the other web nodes**, not from
the machines that published. Found 11 Dec: localbox-006 joined the tunnel
knowing only 6 of the group's 27 sites, because a web node added later
learns a site only when its publisher runs `yggstore site announce`, and
one publisher (localmail) was off. So a web node goes on the tunnel only
once it serves every site the others serve (`yggstore site status`), and
it fetches what it lacks from another web node.

Two rules already hold and stay: a web node on the tunnel must take mail
(or the Worker's post can land on one that can't); and the Worker holds
what no web node takes.

### 2. Who may send as whom comes from the group, not from a file

Today the desktop's `mail-out.json` lists Peter's diode.co.za address and the
others by hand. Copy that file to three places and they drift apart.

Instead, a member's addresses go in the member list (like the names the
admin gives, which a web node already trusts: `peers.MailOwner`), and
the admin's list reaches every node as it does now. `mail-out.json`
keeps only the sending server, user and password, identical everywhere.
The Worker's `MAILBOXES` is then made from the same list, so adding an
address is one step in one place.

### 3. Parts spread by place, not only by machine

Placement already keeps a machine from holding too many of an item's 10
parts (`Peer.Host`, `Machine()`). Add a **place** to each peer
(`"place": "home"`), and apply the same limit to places: with 6+4, no
place holds more than 4 parts, so any 6 survive the loss of a place.
That needs at least three places that store; we have five. Repair moves
parts to meet the new limit over the following days, gently.

Until then, a home outage leaves some items unreadable (not lost) until
the line is back.

### 4. Mail can be read with any one place gone

Worked out in full in [mail anywhere](mail-anywhere.md): every mailbox a
Maildir of plain `.eml` files, stored across the group, readable from any
point in the network with the key only on the owner's devices.

Messages are already sealed for the owner's sharing code and stored as
parts in the group. What ties reading to one node is that only that
node holds the key and the list of stubs.

- **The list of stubs** goes in the group too: a small sealed index of
  the mailbox (as the recovery copy does for files), updated as mail
  comes in, so any of the owner's devices can rebuild the mailbox.
- **The key** lives on more than one of the owner's own devices (desktop
  and laptop, or a passkey-wrapped copy for the browser). It is never
  given to a web node.
- **Reading:** the mail bridge (IMAP/SMTP for Thunderbird) runs on any
  device that has the key, not only the desktop. Webmail at
  `my.withcare.co.za/mail` fetches the sealed messages from any web node
  and opens them in the browser, the way `academy-test /lessons/` already
  serves members-only pages.

### 5. Off localmail, planning for it never coming back

localmail went dark on 10 Dec. It is Peter's machine, at Tim's office,
so the plan has two halves: move everything off it now as if it were
gone, then fetch the machine, plug it in somewhere better, and make it
an ordinary box (a web node in a third place, design 1).

What still needs localmail (checked 11 Dec):

| What | If it never comes back | Plan |
|---|---|---|
| Peter's mail at localmail.uk, peterretief.org, ngoacademy.co.za, gurdjieff.org.za and two nix64bit.com addresses | held, then lost after 7 days | into Peter's group mailbox now, a folder per domain, as diode.co.za and nix64bit.com went on 11 Dec |
| Tim's people at messagemate.co.za (four mailboxes, a list address, the catch-all) | held from 10 Dec; the oldest expire on 17 Dec | Tim chooses by 15 Dec: forward to addresses they already read, or mailboxes on a box (webmail now, their mail program once the bridge runs on their machines, step 3 of mail-anywhere) |
| Their old mail (MySQL on localmail) | only copy is on the machine, and in Outlook's local cache on their laptops | export to `.eml` from the machine; failing that, from Outlook (File › Export) |
| Tim's outgoing mail (Postfix, then Cloudflare) | Outlook can't send | Outlook straight to Cloudflare's SMTP, with a token made for it |
| The nix64bit.com website | down (530); no copy in YGGSITES | copy it off the machine into YGGSITES, publish on the group |
| Tim's person on localmail (his two sites, his group address) | sites stay up (served from the group); his group mail can't be collected | move him to a box that's up (004) if the machine isn't back by then |
| localmail's share of stored parts (2 of 10 for many items) | items still open (8 left), with less to spare | repair rebuilds them elsewhere; Remove the node only once it's clear it won't return to the group |
| The old tunnel (hometunnel) and its DNS: ingest, mta-sts, mail., nextcloud., ssh., ygg.localmail.uk | dead names | delete once nothing uses them |

Bringing the machine back somewhere better: everything it runs dials
out (Cloudflare tunnel, Yggdrasil, Tailscale), so any internet line
works; check first that its network isn't set to a fixed address on
Tim's office network. Once it's up: read `~/netcheck/log` for why it
went, export the mail, stop Postfix, Dovecot and MySQL, and keep it as a
storage node and web node.

Tim's addresses move only with his OK, after a test on Windows.

### 6. Outgoing mail

Every web node relays through Cloudflare Email Sending. If Cloudflare
sending fails, the standby is SMTP2GO (its DNS records are kept on
withcare.co.za on purpose): change `smtp`, `user` and `password` in the
one shared `mail-out.json`.

## Build order

Each step ends with its check. Nothing in a later step depends on doing
an earlier one twice.

1. **Done 11 Dec.** Worker holds mail no web node takes (KV, retried every
   5 min, 7 days). Check: a local test of down, retry and delivered;
   live mail still arrives at once.
2. **localbox-006 as a web node** (Saldana). 11 Dec: files added and
   web, mail-in and mail-out on; taken off the tunnel again after 6
   minutes because 7 people's pages (alexander., kath., tim.,
   messagemate-test, peterretief., tommy., flowstone.web.za) hadn't
   reached it. First: new web nodes catch up from other web nodes (above);
   then put `-web-tunnel` back.
   Check: it shows on the tunnel; with the desktop's and 004's tunnel
   connections stopped, a site opens and a test message arrives.
3. **A third place**: localbox-003 at Alexander's (with his OK, and with
   its own tokens first), or localmail once it's back. Same check.
4. **Senders from the member list** (design 2). Check: sending as
   Peter's diode.co.za address works through each web node in turn.
5. **Places in placement** (design 3). Check: a test item's parts, no
   more than 4 in any place; reading it with home switched off.
6. **Mailbox index in the group and the bridge on a second device**
   (design 4). Check: with the desktop off, Thunderbird on the laptop
   reads and sends.
7. **The rest of localmail's addresses** (design 5), Tim's last.

## Drills

Once steps 2 and 3 are in, and every few months after:

- **Pull home:** stop the tunnel and mail intake on the desktop and 004
  for an hour. Sites open, mail arrives, nothing held at Cloudflare.
- **Pull Alexander's:** stop 003's node. Same.
- **Pull Saldana:** stop 006's node (after hours). Same.
- **Pull everything:** stop all web nodes for 15 minutes. Sites are down
  (expected); mail is held at Cloudflare and arrives within 5 minutes of
  the first web node coming back.
