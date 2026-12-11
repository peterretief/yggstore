# Mail anywhere: mailboxes as text folders in the group

Status: design, 2026-12-11. Part of [redundancy](redundancy.md).

## What Peter asked for

1. Every mailbox is **plain text files**: no MySQL, no mail server's own
   database.
2. Those files are **stored across the group** like any other yggstore
   folder (encrypted, split 6+4), not on one box.
3. Mail can be **read and sent from any point in the network**: any
   member's node, any box, any web node, with no one machine needed.

## Where we are

The group mail (peter@withcare.co.za, and since 11 Dec Peter's addresses at
diode.co.za, nix64bit.com and messagemate.co.za) is part-way there. On the desktop,
`~/.yggstore/mail` holds, per message:

| File | What | In the group? |
|---|---|---|
| `ID.sealed` | the message as it arrived (`.eml`), sealed for the owner | yes, as 6+4 parts |
| `ID.ystub` | where those parts are | **no**, only here |
| `ID.json` | folder (Inbox, Sent…), flags (read, junk), UID | **no**, only here |
| `folders.json` | the folder list and UID counters | **no**, only here |

So the messages survive the desktop, but the mailbox (which messages,
in which folder, read or not) doesn't, and only the desktop can open
it. localmail is worse: its mail is rows in MySQL on one box.

## The design

### 1. A mailbox is a Maildir

Maildir is the plain-text layout every mail program understands: a
folder per mail folder, one `.eml` file per message, the flags in the
file name.

    mail/
      INBOX/cur/1765433847.a3f9c2:2,S       a read message
      INBOX/new/1765440012.77be01           not seen yet
      Sent/cur/1765436120.c01d55:2,S
      Junk/cur/...
      Archive/2025/cur/...

Each file is a normal `.eml` (RFC 5322 text). Moving a message to
another folder, or marking it read, is renaming the file. Nothing else
is needed to rebuild the mailbox: no database, no `folders.json`. (UIDs
for IMAP come from the file names, kept in a small text file per folder
that any reader can rebuild.)

### 2. The Maildir is a yggstore folder

The mailbox is stored like a person's files: every file sealed for the
owner and split into 10 parts across the group, any 6 bringing it back,
no place holding more than 4 ([redundancy](redundancy.md), design 3).

What lists the folder (the names, and where each one's parts are) is
stored in the group too, sealed for the owner: a small entry per file
in the group's name tree (as YGGTHREADS does for records), so adding,
renaming or deleting one message changes one entry, and two devices
working at once don't overwrite each other's changes.

No node keeps the only copy of anything. A node may keep a local cache
of the mailbox for speed; losing the cache loses nothing.

### 3. Mail coming in is written by whichever web node takes it

The Worker seals each message for the owner as now. The web node that
takes it adds it to the owner's `INBOX/new/` in the group: it stores the
parts and adds the name entry. Sealing is to the owner's public key, so
a web node can **add** mail to a mailbox without being able to **read**
any of it. The owner's node no longer has to be up for mail to be
filed.

### 4. Reading and writing from anywhere, with the key only on your own devices

The key that opens the mail never leaves the owner's own devices
(desktop, laptop, phone). That is what makes "anywhere" safe: any
machine can carry the mail, only you can open it.

- **Thunderbird or any mail program:** the mail bridge (IMAP/SMTP on
  localhost) runs on whichever of your devices you're at, reads the
  Maildir from the group, and opens messages with the key there. Today
  it only runs on the desktop; any joined device can run it.
- **A browser, from anywhere:** `my.withcare.co.za/mail` on any web node
  serves the page and the sealed files; the browser opens them with the
  key, unlocked by your passkey. Nothing readable passes through the web
  node. (The members-only lessons at academy-test already work this
  way.)
- **On a box's own network:** a box's webmail reads the same Maildir,
  for people whose key is kept on their box.
- **Sending:** from any of the above, through any web node's relay
  (redundancy, design 1 and 2); the sent copy is written to `Sent/` in
  the group.

### 5. localmail's mail moves into it

When localmail is back, each of its mailboxes is exported once from
MySQL as `.eml` files into a Maildir and stored in the group, folder by
folder. Then its addresses' Email Routing rules point at the group mail
(as diode and nix64bit already do), and Postfix, Dovecot and MySQL stop.
Tim's mailboxes move with his OK and after a test on Windows.

The existing group mailbox (`~/.yggstore/mail`) converts the same way:
each `ID.sealed` + `ID.json` becomes a file in the Maildir with its flags
in its name.

## Build order

1. **Maildir in the group, written by the desktop.** The desktop's
   mailbox becomes a Maildir stored as a yggstore folder; the bridge and
   the dashboard read it. Check: Thunderbird shows the same mail, flags
   kept; the desktop's local copy deleted and rebuilt from the group.
   **Done 11 Dec** (`internal/mail/maildir.go`): the desktop's 365
   messages were filed into a Maildir with every folder, flag and UID
   kept; a copy with every message file deleted was rebuilt from the
   group with none different; new mail lands in `INBOX/new` as text.
   The listing is still a recovery-copy snapshot, not live per-file
   entries in the group (that comes with step 2). Boxes still run the
   old layout until they are updated (they convert the same way).
2. **Web nodes file incoming mail.** Check: with the desktop off, mail
   arrives; when it's back, it's already in the Inbox.
   **Built 11 Dec, live on the desktop only** (`internal/maillog`,
   `internal/mail/logsync.go`). Each mailbox has a log on every web
   node: one line of text per change (`mail-log/BOX.jsonl`), sealed for
   the owner, copied to the other web nodes at once and caught up from
   them every minute. The web node that takes a message writes "add"
   with where its parts are; the owner's devices write add / set
   (folder, flags) / delete, each with a check only the owner's key can
   make, so nobody else can move or delete their mail. A device applies
   the log in one order, newest change per message wins. The desktop
   put its whole mailbox in the log; an empty mailbox elsewhere, with
   only the key and one web node, was rebuilt from the log and the
   group with all 373 messages, folders and flags the same. A message
   whose parts can't be reached now is tried again later and doesn't
   hold up the rest. Still to do: deploy to 004 and 006 so the log is on
   more than one web node (until then it is on the desktop only), and
   the check above with the desktop off.
3. **The bridge on a second device.** Check: with the desktop off,
   Thunderbird on the laptop reads, files and sends.
4. **Webmail in the browser, opened with a passkey.** Check: from a phone
   on mobile data, with the desktop off.
5. **localmail's mailboxes exported and moved**, Peter's first, Tim's
   last.

## Questions this leaves

- **Search:** across a big mailbox without a server index. A sealed
  search index in the group, kept by the owner's devices, is likely
  enough.
- **Size:** attachments make most of a mailbox's bytes; their parts
  count against the owner's quota like any file.
- **Losing every device with the key** loses the mail. The key needs the
  same recovery as files' keys ([recovery](recovery.md)): a printed or
  passkey-held copy.
