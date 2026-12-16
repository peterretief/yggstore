# yggstore docs

## Start here

- [Host your first client](host-a-client.md): a client's site, domain and mail, step by step
- [Set up your storage box](storage-box-guide.md): a box from scratch, step by step
- [Make a website](howto-website.md): a site from a folder, step by step
- [Build a site app](howto-site-app.md): a site with code and data, step by step

## How to

- [Publish and preview websites](sites.md), from a folder, a dashboard or `git push`
- [Set up and run a box from its own screen](box-setup.md)
- [Run a box in Docker](docker-box.md)
- [Use email at your own domain](mail.md)
- [Sync laptops and phones with a box](hub.md)
- [Open your files from other devices](remote-dashboard.md)
- [Work from anywhere after losing a computer](recovery.md)
- [Give storage to people without a box](gateway.md) ([testing it in Docker](gateway-docker-test.md))
- [Move a website to another machine](move-site.md)
- [Develop and deploy the group's sites](deploy.md)

## Reference

- [Using yggstore](using-yggstore.md): how it works, commands, the outbox, the dashboard
- [Code map](https://get.withcare.co.za/code-map/): every package, what it builds on, and the functions in each file (`docs/code-map.html`; rebuild it with `go run ./tools/codemap -o docs/code-map.html`)
- [Command-line cheatsheet](cli-cheatsheet.md)
- [Messaging](messaging.md)
- [Repair](repair.md), [history](history.md), [leases](leases.md)
- [Built-in Yggdrasil](builtin.md), [the mesh](mesh.md), [members on Yggdrasil only](ygg-only.md)
- [Websites for people on a box](box-people-sites.md), [photos and files on their sites](site-uploads.md)
- [Signing in on the web](web-access.md)

## Design

Plans and the reasons behind them. Each page says what's built and what isn't.

| Page | Status |
| --- | --- |
| [Everything is a file](everything-a-file.md) | proposed |
| [Sites from the split: open any site on any machine](sites-from-the-split.md) | proposed |
| [Names on a box's own network](local-names.md) | internal names built; sites and entries proposed |
| [Developers and their clients](developer-areas.md) | proposed |
| [Local apps: a public site with a private part](local-apps.md) | being built |
| [Apps on yggstore: patterns for developers](app-patterns.md) | being built |
| [Accounts anyone can make](trial.md) | built |
| [Site code and data](site-code.md) | mostly built |
| [One login for the group](login.md) | first step built |
| [Boxes claimed by new owners](claim.md) | proposed |
| [Orders and invoices between boxes](suppliers.md) | proposed |
| [Yggs](ygg.md) | wallet built; the rest proposed |
| [Collections of films, books and music](collections.md) | proposed |
| [Members of a site](site-members.md) | proposed |
| [More than one website for someone on a box](more-sites.md) | mostly built |
| [Messages for signs](signs.md) | proposed |
| [Joining with one click](one-click-join.md) | dropped |
| [Signing in by email](email-login.md) | parked |
| [Moving a person to another box](move-person.md) | parked |
| [Admin handover](admin-handover.md) | on hold |
| [Pub/sub use cases](pubsub-use-cases.md) | working notes |
| [Compute](compute.md) | notes |

[How the docs are written](STYLE.md).
