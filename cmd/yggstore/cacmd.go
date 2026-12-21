package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/peterretief/yggstore/internal/groupca"
	"github.com/peterretief/yggstore/internal/peers"
	"github.com/peterretief/yggstore/internal/site"
)

// cmdCA looks after the group's own certificate authority
// (docs/local-names.md), on the admin's machine.
func cmdCA(args []string) error {
	fs := flag.NewFlagSet("ca", flag.ExitOnError)
	peersPath := fs.String("peers", defaultPeers(), "peer list"+peersHelp)
	dir := fs.String("dir", filepath.Join(yggstoreHome(), "ca"), "where the root is kept")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, `yggstore ca: the group's own certificates, for pages on boxes' networks

  yggstore ca init    make the group's root (once, on the admin's machine), limited
                      to the group's .internal domain, .local names and its domain
  yggstore ca root    print the root certificate, for devices to trust
  yggstore ca status  the root's names, fingerprint and end date

  yggstore ca public                       the public names given to boxes
  yggstore ca public give NAME BOX [-a IP] give a box a public name, such as a client's
                      mail.example.org: it gets a Let's Encrypt certificate for it, for
                      mail programs away from its network; -a IP also points NAME at IP
                      (the relay) in Cloudflare
  yggstore ca public take NAME             take a public name back

`)
		fs.PrintDefaults()
	}
	if len(args) == 0 {
		fs.Usage()
		return errors.New("say init, root or status")
	}
	what := args[0]
	if what == "public" {
		return caPublic(*dir, args[1:])
	}
	fs.Parse(args[1:])
	ca := &groupca.CA{Dir: *dir}
	switch what {
	case "init":
		list, err := peers.Load(*peersPath)
		if err != nil {
			return err
		}
		domain := peers.GroupDomain(list)
		if domain == "" {
			return errors.New("the group has no domain (\"domain\" on the admin's entry)")
		}
		made, err := ca.Init(domain+" group root", groupca.Permitted(peers.InternalDomain(list), domain))
		if err != nil {
			return err
		}
		if !made {
			fmt.Println("The group already has a root here:")
		} else {
			fmt.Println("Made the group's root:")
		}
		return caStatus(ca)
	case "root":
		b, err := ca.RootPEM()
		if err != nil {
			return fmt.Errorf("no root here (yggstore ca init): %w", err)
		}
		os.Stdout.Write(b)
		return nil
	case "status":
		return caStatus(ca)
	}
	fs.Usage()
	return fmt.Errorf("not a ca command: %s", what)
}

func caStatus(ca *groupca.CA) error {
	b, err := ca.RootPEM()
	if err != nil {
		return fmt.Errorf("no root here (yggstore ca init): %w", err)
	}
	cert, err := groupca.ParseCert(b)
	if err != nil {
		return err
	}
	fmt.Printf("  %s\n  may sign for: %s\n  fingerprint (SHA-256): %s\n  until: %s\n  kept in: %s\n",
		cert.Subject.CommonName, strings.Join(cert.PermittedDNSDomains, ", "), groupca.Fingerprint(cert),
		cert.NotAfter.Format("2 Jan 2006"), ca.Dir)
	return nil
}

// caPublic gives boxes public names, for Let's Encrypt certificates.
func caPublic(dir string, args []string) error {
	pub := &groupca.Public{Dir: dir}
	if len(args) == 0 {
		m, err := pub.Names()
		if err != nil {
			return err
		}
		if len(m) == 0 {
			fmt.Println("No public names given (yggstore ca public give mail.example.org BOX).")
		}
		for n, box := range m {
			fmt.Printf("  %s  →  %s\n", n, strings.ReplaceAll(box, ",", " and "))
		}
		return nil
	}
	fs := flag.NewFlagSet("ca public", flag.ExitOnError)
	ip := fs.String("a", "", "also point NAME at this IPv4 address in Cloudflare (DNS only), such as the relay's")
	token := fs.String("cloudflare-token", filepath.Join(yggstoreHome(), "cloudflare-api.token"), "Cloudflare API token file (for -a)")
	switch {
	case args[0] == "give" && len(args) >= 3:
		fs.Parse(args[3:])
		name, box := args[1], args[2]
		list, err := peers.Load(defaultPeers())
		if err != nil {
			return err
		}
		known := false
		for _, p := range list {
			known = known || (strings.EqualFold(p.Name, box) && !p.Gateway)
		}
		if !known {
			return fmt.Errorf("%s isn't a box in the group's list", box)
		}
		if err := pub.Give(name, strings.ToLower(box)); err != nil {
			return err
		}
		fmt.Printf("Gave %s to %s; it asks for its certificate within the hour.\n", name, box)
		if *ip != "" {
			cf, err := cloudflareFrom(*token)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			added, err := cf.A(ctx, strings.ToLower(name), *ip, "yggstore: mail programs, through the relay")
			if err != nil {
				return err
			}
			if added {
				fmt.Printf("Pointed %s at %s.\n", name, *ip)
			}
		}
		return nil
	case args[0] == "also" && len(args) == 3:
		list, err := peers.Load(defaultPeers())
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(list, func(p peers.Peer) bool { return strings.EqualFold(p.Name, args[2]) && !p.Gateway }) {
			return fmt.Errorf("%s isn't a box in the group's list", args[2])
		}
		if err := pub.Also(args[1], args[2]); err != nil {
			return err
		}
		fmt.Printf("%s now has %s too (as a standby); it asks for its certificate within the hour.\n", args[2], args[1])
		return nil
	case args[0] == "take" && len(args) == 2:
		return pub.Give(args[1], "")
	}
	return errors.New("yggstore ca public [give NAME BOX [-a IP] | also NAME STANDBY-BOX | take NAME]")
}

// cloudflareFrom is the Cloudflare API with the token in path.
func cloudflareFrom(path string) (*site.Cloudflare, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("Cloudflare token: %w", err)
	}
	return &site.Cloudflare{APIToken: strings.TrimSpace(string(b))}, nil
}

// cloudflareDNS adds Let's Encrypt's proof records, reading the token each
// time so a new one needs no restart.
type cloudflareDNS struct{ path string }

func (d cloudflareDNS) AddTXT(ctx context.Context, host, value string) (func(), error) {
	cf, err := cloudflareFrom(d.path)
	if err != nil {
		return nil, err
	}
	return cf.AddTXT(ctx, host, value)
}
