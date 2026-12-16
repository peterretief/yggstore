# Everything is a file

**Design, not built yet** (14 Dec 2026). This page plans how to make every
piece of yggstore a file, so that any of it can be shared the way files
already can be: sealed, split into *n* parts across the group, any *k* of
them bringing it back. Sharing stays a choice: a file can be kept on one
machine if its owner wants. With that done, nothing has to live only on one
machine, and any machine can be replaced from the group.

## The idea

yggstore already stores files well. A file shared with the group is
sealed for whoever may read it, split into *n* parts (*k* of them enough)
across machines in different places, and brought back with its stub ([using yggstore](using-yggstore.md)). Losing a machine loses
nothing, and repair puts the missing parts back ([repair](repair.md)).

Much of what yggstore *runs on* isn't stored that way yet. Many machines
hold a file that is the only copy of something:

- a box's list of its people;
- a web node's record of who's signed in;
- the file that says who may send mail as whom.

When that machine goes, so does that file. The localmail outage showed
what that costs: Tim's mail lived in one database on one machine.

If everything is a file, the one storage system everyone trusts carries
all of it. The aim is that every machine is **a cache and a worker**: it
keeps working copies for speed, and does the work, but its disk holds
nothing the group couldn't give back.

## What is a file already

| Thing | Stored as | Brought back from the group |
|---|---|---|
| People's files | sealed files, split | yes |
| Websites (static) | a folder of files per site | yes |
| Members-only pages | encrypted static files, a key per member (the academy-test lessons) | yes |
| Mail | Maildir: one plain `.eml` per message ([mail anywhere](mail-anywhere.md)) | yes, through the mailbox log |
| yggsigns, yggthreads apps | append-only entries per name, kept in batches | yes (`restore`) |
| A member's own state | the **recovery copy**: stubs, sharing key, contacts, names, mail folders ([work from anywhere](recovery.md)) | yes, with the link and the web nodes' half key |
| yggstore itself | the release files served at get.withcare.co.za | yes |

So the pattern exists and is proved three ways:

- **whole files** (sites, people's files);
- **append-only entries** (threads, the mailbox log);
- **a sealed bundle of small state** (the recovery copy).

## What isn't a file yet

These live on one machine's disk, and in most cases nowhere else. The
list comes from the state folder on the desktop and on localbox-004 as
they are today.

| Thing | Where it lives | If that machine is lost |
|---|---|---|
| A box's people: names, password hashes, passkeys, limits, forwarding (`hub.json`) | the box | the web nodes have part of it (sign-in); the rest is gone |
| Box people's sharing keys (`keys/*.key`) | the box | their mail and files can't be opened |
| A box's names, invites, devices, contacts | the box | gone |
| Web node sign-in records (`light.json`) | each web node, sent between them | another web node has it |
| Site data entries (forms, contact messages) | each web node, sent between them | another web node has it |
| Mailbox logs (`mail-log/`) | each web node, sent between them | another web node has it |
| Who may send as whom (`mail-out.json`) | the desktop and 006, by hand | the other copy, if it was kept in step |
| The group's member list (`peers.json`) | every machine, by hand | other machines have it |
| Tokens for Cloudflare and the mail Worker | the machines that use them | must be made again |
| The mail Worker's address list (`MAILBOXES`) | Cloudflare, and a file on the desktop that isn't in git | Cloudflare still has it |
| Stubs (`.ystub`) for things outside the recovery copy | the machine that stored them | the file can't be found |

Web node data is already on more than one machine, but as whole copies
passed from node to node, not as files in the group. A new web node has to
catch up from the others; if every web node in a place went at once, it
would come back from wherever the other copies are. That works, but it is
a second way of sharing data, beside the group's own.

## Three kinds of thing

Everything yggstore keeps falls into one of three kinds. Each becomes a
file in its own way.

### 1. Content: a whole file

Pages, photos, messages and release files. These are files already.
Nothing changes except: **make sure each has its stub kept somewhere other
than the machine that wrote it** (see "The root" below).

### 2. Records: entries, not a file rewritten

A box's people, a site's form entries, who may send as whom, a mailbox's
flags. These change often, and more than one machine may change them.

Rewriting a whole `hub.json` each time and storing it as one file would
work, but two writers would overwrite each other. Instead, every change
is an **entry**:

- small, time-stamped, sealed for whoever may read it, never changed
  afterwards;
- appended to a thread under a name, as yggthreads does;
- kept in the group in batches, as yggsigns does now.

The file a program reads, such as `hub.json`, becomes a **view**: rebuilt
from the entries whenever it's missing, and thrown away without loss.

This is how the mailbox log already works, and why it can rebuild a
mailbox exactly (373 of 373 messages, with folders and flags).

### 3. Secrets: sealed, never in plain

Sharing keys, the recovery key halves and tokens can't be "shared" the way
a page is: whoever has the key opens everything. They still become files,
but:

- each secret is **sealed for the people who may use it**: a person's key
  for the person (opened on their own devices); a box's tokens for the
  box and the group's admins;
- the one secret that opens the rest (a person's or a box's **root key**)
  is never stored whole in the group. It's held in two halves, as the
  recovery copy does now: one half on the web nodes, one half with the
  owner (in the link, on a USB stick, or printed).

Splitting a key into halves is to secrets what the split is to files: no single
holder has it, and losing one holder doesn't lose it. Later, the halves
could become a 2-of-3 split (web nodes, owner, a person the owner trusts).

## The root

Every file is opened by its stub, so the question is always "where are
the stubs?". The answer is a chain:

1. Each owner (a member, a box, a web node's own state) has **one root
   file** in the group. It lists the stubs of everything else they own:
   their entry batches, their content, their sealed secrets.
2. The root file is sealed with the owner's root key, which is kept in
   halves (above).
3. The web nodes keep, for each owner, the **stub of their latest root
   file**. They can't open it, as they already can't open recovery copies.

To bring anything back, you need only:

- the group (any *k* parts of each file);
- any one web node (for the root's stub and its half key);
- your own half of the root key.

This generalises the recovery copy, which is already a root file for a
member's desktop. The work is to give **boxes** and **web nodes** one
too, and to move into entries the records that the recovery copy now
holds as a bundle.

## Rules for anything new

- **The group holds the truth; disks hold caches.** If deleting a file on a
  machine loses something, that thing is not yet in the group.
- **One writer per file, or entries.** A file is written by one machine
  (its stub changes); anything two machines may change is entries.
- **Sealed for its readers, every time.** No plain copy in the group, ever;
  web nodes may add sealed entries they can't read (as with incoming mail).
- **Views can be rebuilt.** Indexes, `hub.json`, `light.json`, search
  databases: each has a command that rebuilds it from the group, and a
  test that the rebuild matches.
- **A restore drill proves it.** A thing is "in the group" only once a
  machine wiped clean has brought it back.

## What stays outside

Some things aren't worth making files, and should be said plainly:

- **Things that last seconds:** browser sessions in flight, rate limits,
  locks, mail being passed along. Losing them means signing in again or a
  retry, nothing more.
- **Cloudflare's own settings:** DNS, the tunnel and the Worker. They are
  outside the group by choice ([redundancy](redundancy.md)). What we feed
  them (the Worker's address list) can be generated from files in the
  group, so it never has to be typed in again.
- **The hardware's own settings:** BIOS power settings, a UPS. The
  localmail outage was power, not data; files don't fix that.

## Build order

Each step ends with a restore drill on a test machine, not a real box.

Websites come first, in their own plan: [sites from the split](sites-from-the-split.md)
serves every site straight from its parts, so no machine needs a whole
copy and any machine can open one.

1. **A check that lists only copies.** `yggstore audit` walks a machine's
   state folder and reports each file that the group can't give back.
   Today's table above is its first output; the list shrinks with each
   step.
2. **Boxes: people as entries.** A box writes each change to its people
   (added, password, passkey, limits, forwarding) as entries, kept in the
   group; `hub.json` becomes a view. People's sharing keys go in sealed
   files, each for the box and that person. Drill: wipe a test box, give
   it its root key, and its people, keys and mail come back.
3. **A root file per box and per member.** The recovery copy becomes the
   member's root file; boxes get one too. Web nodes keep the latest root
   stubs.
4. **Web nodes from the group.** Sign-in records, site entries and mailbox
   logs are kept in the group as entries, not only passed between nodes.
   A new web node fills itself from the group. This also fixes the gap
   where 006 didn't get every site when it joined.
5. **Group settings as entries.** Who may send as whom, the member list
   and the Worker's address list become entries signed by an admin. Each
   machine's `mail-out.json` and `peers.json` become views. The Worker's
   list is made from them, never by hand.
6. **Tokens sealed.** Each token is sealed for the machines that use it and
   the admins, so a replacement machine gets its tokens from the group.
7. **The root key in three.** Optional: 2-of-3 instead of two halves, so a
   person who loses their half isn't locked out.

Steps 2 and 4 matter most: they are the ones that would have let a
replacement machine take over Tim's mailbox and sign-in on its own.

## Questions to settle

- **Who holds a box's root key half?** The box's owner, on a USB stick
  (as in the admin handover plan), or the group's admins too?
- **How much history to keep?** Entries keep everything. Do we keep all of
  a box's history, or roll it into a fresh starting point every so often,
  dropping old entries?
- **Group settings signed by whom?** Any one admin, or two for changes like
  who may send as an address?
- **Speed.** A box opens its people from `hub.json` in a millisecond. The
  view stays on disk, so that doesn't change, but a cold start from the
  group (the drill) will take seconds to minutes. Is that acceptable?
