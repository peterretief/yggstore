# Email on the group

Get email at your own domain without a mailbox provider. Each message is
encrypted for you as it arrives and stored across the group, so a lost disk
loses no mail.

```mermaid
flowchart LR
  S["sender's mail server"] --> ER["Cloudflare<br/>Email Routing"]
  ER --> WK["mail Worker<br/>seals it for you"]
  WK -- "tunnel" --> W1["web node"] & W2["web node"]
  W1 -- "stored in the group,<br/>notice to your node" --> Y["your node"]
  Y --> D["your dashboard"]
```

Incoming mail passes through Cloudflare Email Routing, which hands it to a
small Worker that seals it for your sharing code; from then on only you can
read it. Outgoing mail goes through an SMTP relay. Neither keeps it. Email
itself isn't private: Cloudflare sees each message before it's sealed, and
senders keep their copies. Treat it as ordinary email, stored well.

## Read and write mail

- **On your dashboard:** **Mail** lists your messages; open one to read
  it, download attachments or the whole message (`.eml`), **Reply**, or
  **Write** a new one.
- **In a terminal:** `yggstore mail list`, `yggstore mail read ID`, and

  ```sh
  echo "Hello" | yggstore mail send -to someone@example.net -subject "Hi"
  ```

Messages are plain text, up to 50 recipients, and 60 an hour. A copy of
each goes to **Sent**. A node that was off collects its mail when it's back.

Mail between members stays in the group. A message to an address the
group gives (a member's name, or someone's own domain on a box) is sealed
for the recipient by the web node and stored, as incoming mail is: it
never goes out to the internet and back, Cloudflare never sees it, and it
arrives when the internet is down as long as the machines reach each other.
Everyone else's copy goes out through the relay. If the recipient's node
can't be told just now, their copy goes out too, and comes back in through
Cloudflare as before.

### Internal addresses: mail that never leaves the group

Every name the group gives has an internal twin at the group's `.internal`
domain: `anna@example.org` is also `anna@example.internal`, the same
mailbox. The `.internal` domain is set aside for private networks, so
nothing on the internet can send to it, and the web nodes never send it
out:

- Mail to an internal address is delivered only in the group. If the
  recipient's node can't be told just now, the sender gets an error and
  tries again later; it doesn't go out through Cloudflare instead.
- Mail from an internal address may go only to the group's own addresses,
  ordinary or internal; anyone else is refused before anything is sent.
- On the dashboard, **Write** has a **From** choice between your address
  and your internal one, and a reply to a message that came to your
  internal address starts from it. In a terminal: `yggstore mail send
  -from anna@example.internal ...`.

### Local addresses: everyone on a box

Every person on a box has a local address from the moment they're on it,
name or no name: their name there, at the box's short local domain,
`local.N` for localbox-00N, such as `kath@local.4` on localbox-004 ("Kath
Smith" is `kath-smith@local.4`; a box whose name has no number is
`local.NAME`). The longer form these began with,
`kath@localbox-004.withcare.internal`, still reaches them. Like the internal addresses, it works only inside the
group: anyone in the group can write to it, and they can write to anyone in
the group, but nothing comes in from outside or goes out.

- The box tells the web nodes each person's sharing code with the rest of
  what it says about its people; mail to a local address is sealed for it
  and goes to the box, which files it in their mailbox as usual.
- Only the box sends as its own people's local addresses.
- Someone without a name in the group sees their local address on their
  mail page on the box, and writes from it; forwarding to an address
  outside isn't offered for it.


The mail page shows a person's addresses inside the group (their local
address, and their name's internal twin) beside their address, offers them
under **From**, and a reply to a message that came to one starts from it.
Mail delivered to any address inside the group is filed in the mailbox's
**Local** folder.
- Apps that sign people in with the group know such a person by it.

### Webmail on the box's own network

Someone on a box opens `http://BOX.local/webmail` (or the box's address on
the site's network, with `:7490` where port 80 is taken) on a phone or
laptop on the site's Wi-Fi, signs in with their name on the box and their
box password, and has the same mail page as on the web. It needs no
internet and nothing joined to Yggdrasil; it answers only the local
network, and its sessions stay on the box. A temporary password is changed
at the first sign-in. Away from the site, `my.DOMAIN/mail` opens the same
mail after signing in there.

### Shared mailboxes: support, sales, accounts

Every box has three shared mailboxes, `support@local.N`,
`sales@local.N` and `accounts@local.N`, which take mail from inside the group like any
local address. Anyone on the box's own network opens them, with no
password, from the box's info page, `http://mail.local/info` (or
`http://BOX.local/info`), which also links to `/webmail` for their own
mail. Like webmail, the page answers only the local network, and nothing
that comes through a proxy or a tunnel; nothing from the internet reaches
these addresses, which matters with no password on them.

The hub adds them when it starts (`-shared-mail support,sales,accounts`;
`""` for none). If someone on the box already has one of the names, that
shared mailbox isn't made, and the hub's log says so. The box's admin
removes one like a person, and it stays removed.

A shared mailbox can pass a copy of everything that comes to it on to an
address for the whole group (`-shared-copy
support=signs-support@withcare.internal,sales=…`), such as a Notes table
that makes each one a record. The copy is from the box's address, says
which box (`X-Box`) and who wrote (`X-Original-From`, and Reply-To), and is
marked `Auto-Submitted: auto-forwarded`. Apps mark their own emails
`auto-generated` (`yggstore mail send -auto`), and a box never passes on
mail a program sent, or mail from where it copies to, so an app's emails
back to the box don't go round again. The admin's Email page
(`/group-mail`) marks them as shared.

### New mail notices

On their mail page on the box, anyone on a box can press **Tell me about
new mail on this device**: the browser there (a phone, or a computer) then
gets its own notice, "New mail, from Kath", whenever a message reaches
their mailbox, Notes' emails included. The box sends it through the
browser's push service (Google's, Mozilla's or Apple's), encrypted for that
browser (RFC 8291), with its own key; the notice says who the mail is from,
never what it says. **Stop** on the same page, or a device the push service
says is gone, ends it. On an iPhone it works once the page is on the Home
Screen (Share, Add to Home Screen), which the page says.

An app's address has a twin too (`help@example.internal`), and mail to it
is from members by its nature.

## Use a mail program

The dashboard serves your mailbox to mail programs on the same machine:
IMAP on `127.0.0.1:2143` and SMTP on `127.0.0.1:2587`.

1. Run `yggstore mail bridge`. It prints the settings and the password.
2. In Thunderbird, **Add Mail Account** › **Configure manually**, and enter
   them. Connection security is **None**: Thunderbird warns, but the
   connection never leaves your machine.

You get Inbox, Sent, Drafts, Trash, Archives, Junk and your own folders,
with read and flagged marks. Emptying Trash deletes a message from the
group for good. Use `-imap` and `-smtp` on `yggstore dashboard` to change
the ports (`""` turns one off).

### Outlook and other mail programs on a box's network

Someone with a mailbox on a box can use Outlook, Thunderbird or a phone's
mail app on the box's own network. The box serves IMAP and SMTP over TLS,
with the certificate the group's root signs for it
([local names](local-names.md#https-with-the-groups-own-certificates)),
and only to machines on its network.

1. Trust the group's root on the device once (the steps are on that page).
2. Choose your own password first, by signing in to webmail once: a
   temporary password doesn't work in a mail program.
3. Add the account with these settings:

   | | |
   |---|---|
   | Account type | IMAP |
   | Incoming server | `mail.local` (or `BOX.GROUP.internal`), port **993**, SSL/TLS |
   | Outgoing server | the same name, port **465**, SSL/TLS (or **587**, STARTTLS, where the box has it free) |
   | User name | your address, or your name on the box |
   | Password | your webmail password |

#### Away from the box's network

A laptop that travels reaches its box through the relay, at a name of the
client's own domain such as `mail.ngoacademy.co.za`, with a certificate
from Let's Encrypt, so there is nothing to install or trust on the laptop:

1. On the admin's machine, give the name to the box the person's mailbox
   is on, and point it at the relay:
   `yggstore ca public give mail.example.org localbox-004 -a RELAY-IP`.
   The box asks for its certificate within the hour; the admin's node gets
   it from Let's Encrypt, proving the name with a DNS record in Cloudflare
   (`~/.yggstore/cloudflare-api.token` needs DNS edit for the domain). The
   box's key never leaves it, and it renews a month before the end.
2. On the relay, HAProxy passes ports 993 and 465 to the box over
   Yggdrasil with `send-proxy`, and its firewall lets them in.
3. On the box, its Yggdrasil firewall lets the relay's address reach 993
   and 465, and `yggstore hub -mail-relay RELAY-YGGDRASIL-ADDRESS` believes
   the relay's PROXY line about who is connecting (so the limit on wrong
   passwords is per person, not for everyone at once).

In Outlook the server is then `mail.example.org`, port 993 SSL/TLS in and
465 SSL/TLS or 587 STARTTLS out, everywhere. (Where the box's 587 is taken,
by Postfix say, the box takes STARTTLS on another port, `-mail-smtp :1587`,
and the relay passes its 587 there.) The TLS is between Outlook and the box: the
relay only passes it on.

The box only sends from your own addresses, and counts what you send
against the same daily limit as webmail. `yggstore hub -mail-imap`,
`-mail-smtps` and `-mail-smtp` change the ports (`""` turns one off).

### Your own mailbox from your phone

The dashboard's own mailbox (the one the mail bridge serves on this
machine) can be reached from a phone or laptop anywhere, through the relay,
the same way as a box's mailboxes. The mailbox and its key stay on this
machine, so it works while this machine is on.

1. Give this machine a public name and point it at the relay, as for a
   box: `yggstore ca public give mail.example.org THIS-MACHINE -a RELAY-IP`.
   The dashboard asks for its Let's Encrypt certificate within the hour.
2. Start the dashboard with the phone's ports on this machine's Yggdrasil
   address, and the relay's Yggdrasil address:

   ```
   yggstore dashboard … -mail-away-imap [200:…]:1993 \
       -mail-away-smtps [200:…]:1465 -mail-relay RELAY-YGGDRASIL-ADDRESS
   ```

3. On the relay, send the name to this machine and everything else to the
   box as before. HAProxy reads the name the phone asks for in its TLS
   greeting, on 993 and 465 (STARTTLS on 587 can't be told apart this way):

   ```
   frontend mail-imap
       bind 0.0.0.0:993
       tcp-request inspect-delay 5s
       tcp-request content accept if { req_ssl_hello_type 1 }
       use_backend desktop-imap if { req_ssl_sni -i mail.example.org }
       default_backend mail-imap

   backend desktop-imap
       mode tcp
       timeout server 35m
       server desktop [200:…]:1993 send-proxy check inter 30s
   ```

   and the same for 465 to port 1465.
4. If this machine has a firewall, let the relay in on those two ports
   (ufw: `sudo ufw allow in on tun0 from RELAY-YGGDRASIL-ADDRESS to any
   port 1993,1465 proto tcp`).

Only the relay and this machine itself may connect. The password is its
own, apart from the mail bridge's: `~/.yggstore/mail-away.password`, made
the first time (12 letters and digits, such as `kp7-mx2-qa9-tfe`). It is
read at each sign-in, so a new one (at least 12 characters) works at once.
Any user name will do, as there is one mailbox; ten wrong passwords in a
quarter of an hour shut that address out for the rest of it.

On the phone: IMAP, `mail.example.org`, port **993**, SSL/TLS; sending on
the same name, port **465**, SSL/TLS; your address and that password. Add
your other addresses as identities to send from them.

## Old mail: archive it

A big mailbox keeps a machine busy. Mail older than 90 days can be packed
into compressed files and taken out of the mailbox on this machine:

    yggstore mail archive            # -days 90 by default

Each folder's old mail goes into `~/.yggstore/mail-archive/FOLDER/YYYY-MM.tar.zst`
(the messages and their notes; open one with `zstd -dc FILE | tar -t`).
Nothing reads the archive afterwards. It is this machine's own tidying: the
web nodes and your other devices keep their copies, and the mailbox's log
never brings archived messages back here. Stop the dashboard while it runs.

Mail that only has a stub here (after a recovery) is fetched back from the
group only while the machine is idle, 20 messages at a time. Mail is never
stored on a Raspberry Pi: Pis keep their files but take no mail.

## Addresses for members

Every name the group gives is an address and a website: `anna@example.org`
and `anna.example.org`.

1. The member asks for a name on their dashboard, under **Your name** (or
   the box's admin, **W**, for someone on a box).
2. The admin's dashboard gives it at once if it's free, and puts a report
   in the admin's mailbox ("New website and email: ..."). A taken name is
   declined. Names kept for the group (`admin`, `www`, `postmaster` and
   the like) wait under **Requests** for the admin.
3. Mail to the address arrives in the member's mailbox, and they can send
   as it.

**Take back** on the admin's dashboard ends a name. To decide on every name
yourself, start the admin's dashboard with `-approve-names=false`.

## Mail at a client's own domain

Someone on a box with a [domain of their own](host-a-client.md) has one
mailbox for it: every address at the domain comes to them, and they can send
from any address at it. **Take its mail too** under **Names** on the admin's
dashboard sets it up, and changes nothing if the domain's mail already goes
somewhere else. It needs the relay's token to have Email Sending: Edit. The
domain's DMARC reports come to the admin's address.

## Set up mail for a domain

Once, for the group's admin. You need [web nodes](sites.md#setting-up-web-nodes)
and a domain on Cloudflare whose mail isn't used for anything else.

### Receiving

1. **Make a token for the Worker,** on one web node:
   `yggstore mail token ~/.yggstore/mail-in.token`. Copy the file to the
   other web nodes (same path, private), add
   `-mail-in ~/.yggstore/mail-in.token` to each one's `serve` command, and
   restart them.
2. **Give the Worker a way in:** in Cloudflare, add a published
   application route on the web nodes' tunnel, such as
   `mail-in.example.org` → `http://localhost:8480`.
3. **Give the group the domain:** add `"domain": "example.org"` to the
   admin's entry in `peers.json`.
4. **Deploy the Worker:**

   ```sh
   cd deploy/mail-worker
   cp wrangler.example.jsonc wrangler.jsonc   # set INGEST_URL to https://mail-in.example.org/_yggstore/mail
   yggstore mail token ~/.yggstore/mail-in.token | npx wrangler secret put INGEST_TOKEN
   npx wrangler deploy
   ```

   Addresses not in the file's `MAILBOXES` are looked up from the group's
   names. `wrangler.jsonc` holds real addresses, so it stays out of git.
5. **Send the domain's mail to it:** in Cloudflare, the domain's **Email** ›
   **Email Routing**, turn it on, and route the catch-all to the Worker
   `yggstore-mail`.

Send yourself a message: it shows on your dashboard within a minute.

### Sending

These steps use SMTP2GO; any relay with an SMTP login on port 587 or 465
works.

1. **Verify the domain at the relay:** **Sending** › **Verified Senders**,
   add the domain, and add the DNS records it lists in Cloudflare (DNS only).
   If the domain has no DMARC record, add one:
   `_dmarc TXT "v=DMARC1; p=none; rua=mailto:you@example.org"`.
2. **Give the web nodes a login:** add an SMTP user at the relay, then on one
   web node run `yggstore mail relay ~/.yggstore/mail-out.json` and fill in
   the file:

   ```json
   {
     "smtp": "mail.smtp2go.com:587",
     "user": "…",
     "password": "…",
     "senders": {"you@example.org": "200:…"}
   }
   ```

   `senders` gives addresses outside the group's names to a node
   (`yggstore mail address` prints a node's line). Copy the file to the
   other web nodes (mode 600), add `-mail-out ~/.yggstore/mail-out.json` to
   each one's `serve` command, and restart them.

## When something goes wrong

Every web node on the tunnel needs `-mail-in`, since the tunnel can bring
mail to any of them; one without it warns when it starts, and the admin's
dashboard shows **takes no mail** under **Incoming mail**. Refused addresses
are logged on the web node (`mail: refused`) and counted there.

| You see | Check |
| --- | --- |
| nothing arrives | `npx wrangler tail`: 403 means the tokens differ; 503 means the web node couldn't store it or reach your node (the sender retries) |
| "no web node that sends mail is online" | the web nodes' logs: none has a working `-mail-out` file |
| "this node may not send as …" | the address isn't one of your names, and no `senders` entry gives it to you; entries must match on every web node |
| "the mail relay: …" | the relay's answer, such as a wrong login or an unverified domain |
| "Can't open this message" | it was sealed for another sharing code: `MAILBOXES` must have the code `yggstore mail address` prints here |

A web node logs `mail: took ID for NODE` for each message, and your node
`mail: collected ID`.

### Bringing someone's old mail in

When someone moves to the group's mail from another mail server, their old
mail can come with them without stopping the machine that keeps their
mailbox. Copy their Maildir (Dovecot's, for instance) to a machine of the
group that has their sharing key, then:

    yggstore mail import -mailbox /tmp/copy-of-their-box -sharing-key THEIR.key MAILDIR

Each message goes into a new copy of their mailbox there, sealed with
their key and stored in the group, and its arrival goes into the mailbox's
log. Their own mailbox, and any standby, take it from the log at most 50
messages a round (`mail.FetchPerRound`), so thousands of messages come in
over an hour or two without loading anyone's machine. Folders keep their
names (Spam goes to Junk, Archive to Archives); read, answered and flagged
marks are kept; messages marked for deletion are left out. Run it again to
add what arrived since: it remembers what it has added (`imported.txt` in
the copy). Delete the copy, and the Maildir, when it is done.
