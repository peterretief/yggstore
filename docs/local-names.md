# Names on a box's own network

Each box runs a small nameserver for the devices on its own network. It
answers for the group's internal names and passes every other question on
to the network's usual nameservers, so a phone or computer that uses it
loses nothing.

**Status** (14 Dec 2026): the internal names and HTTPS for webmail with the
group's own certificates are built and running on localbox-004. Group sites
and data entries by name are planned (below).

## What it answers

| Name | Answer |
|---|---|
| `BOX.GROUP.internal`, such as `localbox-004.withcare.internal` | that box: its address on the overlay network, and for the box answering, its address on this network too |
| `local.N`, such as `local.4` | the same box, by its short local mail domain ([local addresses](mail.md#local-addresses-everyone-on-a-box)) |
| any other name under `GROUP.internal` or `local.` | doesn't exist; never asked of the internet |
| everything else | passed on to the nameservers the box itself uses |

The group's own names come from the member list (`peers.json`), read again
every half minute, so a new box is known without a restart.

Only devices on the box's own network may ask: the box itself, private
addresses (`10.x`, `172.16–31.x`, `192.168.x`, `fd…`) and link-local ones.
Anyone else is refused. The nameserver doesn't listen on the overlay
network at all.

## Use it

1. On the box's network, find the box's address: the hub's log says
   `names for this network ... at 192.168.0.5:53`.
2. Either set that address as the network's nameserver in the router (every
   device then uses it), or set it on one device only.
3. Check from a device on the network:

   ```sh
   dig @192.168.0.5 localbox-004.withcare.internal
   ```

   You see the box's address on the network.

If the box is off, devices that use only it can't look up any names. Give
the router a second nameserver as well, or set it on single devices
only.

## Settings

`yggstore hub -dns PORT` (default `53`) answers on that port of the box's
address on its own network, and moves when that address changes.
`-dns ""` turns it off.

## HTTPS with the group's own certificates

The group has its own certificate authority: a **root** that the admin's
machine makes once and keeps, and that member devices trust. It signs each
box a certificate for its names on its own network, so webmail there opens
over HTTPS with no internet and no outside authority:
`https://localbox-004.withcare.internal/webmail` or
`https://mail.local/webmail`.

The root is limited, inside the certificate itself, to the group's own
names: its `.internal` domain, `.local` names and the group's domain
(`withcare.co.za`). Even a device that trusts it won't accept it for anyone
else's site, so trusting the group never means trusting it with your
other browsing. Clients' own domains are outside it on purpose.

- **The admin's machine** makes the root once: `yggstore ca init`
  (`yggstore ca status` shows its names, fingerprint and end date). It is
  kept in `~/.yggstore/ca`; `root.key` is private. The node answers boxes'
  requests on `/v1/ca/sign` and gives the root on `/v1/ca/root`.
- **A box** keeps its own key (`~/.yggstore/tls/key.pem`, never sent),
  asks the admin's node for a certificate for `BOX.GROUP.internal` and its
  `.local` names, and asks again a month before the certificate's 90 days
  end. A box can only get its own names. `yggstore hub -webmail-tls ADDR`
  (default `:443`; `""` for none) serves webmail over HTTPS with it.
- **Each device trusts the root once.** On the box's network, download it
  from `http://BOX:7490/group-root.crt` (or `http://mail.local/group-root.crt`
  where the box has port 80), check its fingerprint against
  `yggstore ca status`, and install it as a trusted certificate authority:
  - iPhone/iPad: open the file, install the profile in **Settings**, then
    turn it on under **General › About › Certificate Trust Settings**;
  - Android: **Settings › Security › Encryption & credentials › Install a
    certificate › CA certificate**;
  - Windows: open the file, **Install Certificate › Local Machine ›
    Trusted Root Certification Authorities**;
  - Mac: open it in **Keychain Access**, then set it to **Always Trust**;
  - Linux: copy it to `/usr/local/share/ca-certificates/` and run
    `sudo update-ca-certificates` (Firefox keeps its own list).

Not done yet: the root is only on the admin's machine, not yet sealed in
the group ([everything is a file](everything-a-file.md)); and the
dashboard doesn't yet offer it when a device is added.

## Planned: group sites on the box's network

The aim: on a box's network, `example.org` and the group's other sites
point at the box, so people there can open them, and their mail page, when
the internet is down.

Two things have to be true first, or the box would break the sites for
people on its network instead of helping:

- **The box can serve the sites.** Today only the web nodes keep copies.
  [Sites from the split](sites-from-the-split.md) lets any box serve any
  site from its parts.
- **The box has a certificate for each site.** For sites under the group's
  domain, the group's own root can sign it (above). Clients' own domains
  are outside the root's limits; those would need public certificates.

Until both are done, the nameserver passes site names on as now.

## Planned: data entries by name

Data entries are kept in a tree of names, like domains
([everything is a file](everything-a-file.md)). A name in the tree could
answer, on the box's network, with where its entries are kept and which
machine serves them, so apps and messages find data by name without a
fixed list. What exactly a name should answer is still to be decided.
