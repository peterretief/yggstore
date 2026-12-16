# Sites from the split: open any site on any machine

**Design, not built yet** (14 Dec 2026). This page plans serving websites
straight from their parts in the group, so that no machine needs a whole
copy of a site and any machine in the group can open one. It is the first
part of [everything is a file](everything-a-file.md) to be built.

## What happens now

1. Publishing stores a site's version in the group as **one item**: the
   folder packed into a single archive, sealed and split into parts like any file
   shared with the group
   ([websites on the group](sites.md)).
2. The publisher announces the version.
3. **Every web node downloads the whole version**, unpacks it into its own
   folder, and serves from there. It keeps the live version, the one before
   it and any preview.

So each web node holds a whole, readable copy of every site. Today there
are two (the desktop and localbox-004), both in the same house. The parts
in the group are the safe copy; the web nodes' copies are what visitors
are actually served from.

That stays as it is for now.

## What we want

- **Sites are served from the split.** A web node fetches only the parts
  that hold the file a visitor asked for, and keeps it in a cache it can
  lose at any time.
- **No machine needs a whole copy.** A new web node starts serving every
  site at once, with an empty disk.
- **Any machine can open any site.** Any node in the group can serve a site
  to the tunnel, to its own network, or to you on that machine, from the
  same parts.

## How

### 1. An index for each version

When a version is published, the publisher also stores a small **index**:
for each file, its path, where it starts in the archive and how long it
is, its type, and a hash of its contents. The index is stored in the group
like any file, and its stub goes in the version's announcement.

Versions already published have no index. A node that meets one builds the
index by reading the archive once, and stores it.

### 2. One file at a time

The group can already read part of an item: `files.GetRange` fetches only
the chunks that hold the bytes asked for, from any *k* of their *n* holders.
The network drive already reads files this way.

A web node answers a request by:

1. finding the path in the version's index;
2. taking the file from its cache if it's there and its hash matches;
3. otherwise reading just that file's bytes with `GetRange`, checking the
   hash, putting it in the cache and sending it.

The cache has a size limit and drops the files used least. Deleting it
loses nothing.

### 3. Fast enough for visitors

A file not in any cache costs one fetch of the chunk that holds it. Chunks
are up to 4 MiB, so the first visitor to a cold page waits for a few parts
to arrive over the network. To keep that rare:

- **Warm on publish.** When a version is announced, each web node fetches
  the home page and the files it links to (styles, scripts, pictures). That
  is not a whole copy, just the front door.
- **Pack a site's files in order.** The publisher puts each page next to
  its styles and pictures in the archive, so one chunk tends to hold
  everything a page needs.
- **Smaller chunks for sites,** if measurement shows 4 MiB is too coarse.

### 4. Any machine opens a site

Since serving needs no whole copy, any member's node can do it:

- `yggstore site open NAME` on any machine serves the site at
  `http://127.0.0.1:PORT/` from the split, to look at it there, whether
  that machine is a web node or not.
- A box can serve the group's sites on its own network, for people there
  when the internet is down.
- Any node with the tunnel's token can join the tunnel and serve every
  site at once. Today the token is a file given to each web node by hand;
  in [everything is a file](everything-a-file.md) (step 6) it is sealed in
  the group for the machines allowed to use it.

### 5. What a web node keeps

| Today | Then |
|---|---|
| A whole unpacked copy of every site, 3 versions each | An index per live version, and a cache with a size limit |
| Starts serving a site once it's fully downloaded | Starts serving at once; files arrive as they're asked for |
| A new web node catches up by downloading everything | A new web node serves everything straight away |

A node may still choose to keep whole copies, as an option for a site that
must be fast from the first request. It isn't the default.

## Sites with code and data

Sites that run code on the web nodes ([site code and data](site-code.md))
need their code files before the first request. Those are fetched in full
when the version is announced, as now. Their data entries are already
kept separately and passed between web nodes; moving those into the group
is step 4 of [everything is a file](everything-a-file.md).

## Build order

1. **The index.** Write it on publish; build it for old versions; tests
   that it matches the archive.
2. **Serving from the split.** Behind a flag on the web node
   (`-web-from-split`), with the cache. The two web nodes keep their whole
   copies meanwhile.
3. **Warm on publish** and **pack in order**. Measure the first request to
   a cold page and to a warm one, at home and from Saldana.
4. **`yggstore site open`** on any machine.
5. **A third web node from the split:** localbox-006 at Saldana joins the
   tunnel with an empty disk, so the sites no longer depend on one house.
6. **Switch the two home web nodes over**, once the drills pass, and
   remove their whole copies.

## Drills

- A web node with an empty cache serves every site correctly.
- Two of the group's machines off: every site still serves.
- Publish a new version: every web node serves it within a minute, without
  downloading the whole version.
- First request to a cold page: measured, and written down here.

## Questions to settle

- **How big a cache per node?** For example 200 MB, or a share of the
  node's free space.
- **Which machines may join the tunnel?** Any member's node, or only ones
  the admin names?
- **Should boxes serve the group's sites on their own network,** or only
  their own people's sites?
