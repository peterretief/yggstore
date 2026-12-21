package groupca

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"

	"github.com/peterretief/yggstore/internal/atomicfile"
)

// Public gets boxes certificates every device already trusts, from Let's
// Encrypt, for public names the admin has given them: a client's
// mail.example.org for the box their mailbox is on, so Outlook can reach
// it from anywhere (through the relay) with nothing to install. Unlike the
// group's root this works for any domain, so each name is given to one box
// by hand (yggstore ca public give). Control of a name is proved with a DNS
// record (dns-01) through Cloudflare. The box's key never leaves it: it
// sends a request, as for the group's root.
type Public struct {
	Dir       string // public.json (name → box) and acme-account.key, beside the root
	DNS       DNS    // adds the proof records
	Directory string // ACME directory; "" for Let's Encrypt's
	Logf      func(string, ...any)
	// Wait is how long to let a new DNS record spread before Let's Encrypt
	// checks it; 0 for 20 seconds.
	Wait time.Duration

	mu sync.Mutex // one order at a time
}

// DNS adds a TXT record and returns a func that removes it.
type DNS interface {
	AddTXT(ctx context.Context, host, value string) (remove func(), err error)
}

func (p *Public) path(name string) string { return filepath.Join(p.Dir, name) }

// Names are the public names given to boxes: name → box, or boxes
// separated by commas when a standby has it too (Also).
func (p *Public) Names() (map[string]string, error) {
	b, err := os.ReadFile(p.path("public.json"))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	return m, json.Unmarshal(b, &m)
}

// Give gives name to box ("" takes it back).
func (p *Public) Give(name, box string) error {
	name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	if strings.Count(name, ".") < 2 || strings.ContainsAny(name, " */:") {
		return fmt.Errorf("%q: give a full name, such as mail.example.org", name)
	}
	m, err := p.Names()
	if err != nil {
		return err
	}
	if box == "" {
		delete(m, name)
	} else {
		m[name] = box
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return err
	}
	return atomicfile.Replace(p.path("public.json"), append(b, '\n'), 0o600)
}

// Also gives name to box as well as to the boxes that have it: a standby
// that takes over its mail (docs/mail-standby.md), with its own
// certificate. The name must have been given first.
func (p *Public) Also(name, box string) error {
	name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	box = strings.ToLower(strings.TrimSpace(box))
	m, err := p.Names()
	if err != nil {
		return err
	}
	have, ok := m[name]
	if !ok {
		return fmt.Errorf("%s isn't given to any box yet (yggstore ca public give %s BOX)", name, name)
	}
	if slices.ContainsFunc(boxesOf(have), func(b string) bool { return strings.EqualFold(b, box) }) {
		return nil
	}
	return p.Give(name, have+","+box)
}

// boxesOf splits a name's boxes.
func boxesOf(v string) []string {
	var out []string
	for _, b := range strings.Split(v, ",") {
		if b = strings.TrimSpace(b); b != "" {
			out = append(out, b)
		}
	}
	return out
}

// For are the public names given to box.
func (p *Public) For(box string) []string {
	m, _ := p.Names()
	var out []string
	for _, n := range slices.Sorted(maps.Keys(m)) {
		if slices.ContainsFunc(boxesOf(m[n]), func(b string) bool { return strings.EqualFold(b, box) }) {
			out = append(out, n)
		}
	}
	return out
}

// account is the ACME account key, made once.
func (p *Public) account() (*ecdsa.PrivateKey, bool, error) {
	if b, err := os.ReadFile(p.path("acme-account.key")); err == nil {
		blk, _ := pem.Decode(b)
		if blk == nil {
			return nil, false, errors.New("acme-account.key: not a key")
		}
		k, err := x509.ParseECPrivateKey(blk.Bytes)
		return k, false, err
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, false, err
	}
	der, _ := x509.MarshalECPrivateKey(k)
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return nil, false, err
	}
	return k, true, atomicfile.Replace(p.path("acme-account.key"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), 0o600)
}

// Issue gets a certificate for box's request (PEM), if every name in it
// is given to box. It returns the chain (PEM), leaf first.
func (p *Public) Issue(ctx context.Context, box string, csrPEM []byte) ([]byte, error) {
	blk, _ := pem.Decode(csrPEM)
	if blk == nil || blk.Type != "CERTIFICATE REQUEST" {
		return nil, errors.New("not a certificate request")
	}
	csr, err := x509.ParseCertificateRequest(blk.Bytes)
	if err != nil {
		return nil, err
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, err
	}
	if len(csr.DNSNames) == 0 || len(csr.IPAddresses)+len(csr.EmailAddresses)+len(csr.URIs) > 0 {
		return nil, errors.New("a request for names only")
	}
	mine := p.For(box)
	for _, n := range csr.DNSNames {
		if !slices.Contains(mine, strings.ToLower(n)) {
			return nil, fmt.Errorf("%s isn't given to %s (yggstore ca public give %s %s)", n, box, n, box)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	key, isNew, err := p.account()
	if err != nil {
		return nil, err
	}
	c := &acme.Client{Key: key, DirectoryURL: p.Directory}
	if c.DirectoryURL == "" {
		c.DirectoryURL = acme.LetsEncryptURL
	}
	if _, err := c.Register(ctx, &acme.Account{}, acme.AcceptTOS); err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
		if isNew {
			os.Remove(p.path("acme-account.key"))
		}
		return nil, fmt.Errorf("Let's Encrypt account: %w", err)
	}
	order, err := c.AuthorizeOrder(ctx, acme.DomainIDs(csr.DNSNames...))
	if err != nil {
		return nil, err
	}
	for _, u := range order.AuthzURLs {
		if err := p.prove(ctx, c, u); err != nil {
			return nil, err
		}
	}
	if order, err = c.WaitOrder(ctx, order.URI); err != nil {
		return nil, err
	}
	der, _, err := c.CreateOrderCert(ctx, order.FinalizeURL, csr.Raw, true)
	if err != nil {
		return nil, err
	}
	var out []byte
	for _, d := range der {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: d})...)
	}
	if p.Logf != nil {
		p.Logf("groupca: Let's Encrypt certificate for %s: %s", box, strings.Join(csr.DNSNames, ", "))
	}
	return out, nil
}

// prove answers one name's dns-01 challenge.
func (p *Public) prove(ctx context.Context, c *acme.Client, url string) error {
	z, err := c.GetAuthorization(ctx, url)
	if err != nil {
		return err
	}
	if z.Status == acme.StatusValid {
		return nil
	}
	var chal *acme.Challenge
	for _, ch := range z.Challenges {
		if ch.Type == "dns-01" {
			chal = ch
		}
	}
	if chal == nil {
		return fmt.Errorf("%s: no DNS challenge offered", z.Identifier.Value)
	}
	value, err := c.DNS01ChallengeRecord(chal.Token)
	if err != nil {
		return err
	}
	host := "_acme-challenge." + z.Identifier.Value
	remove, err := p.DNS.AddTXT(ctx, host, value)
	if err != nil {
		return fmt.Errorf("%s: %w", host, err)
	}
	defer remove()
	p.spread(ctx, host, value)
	if _, err := c.Accept(ctx, chal); err != nil {
		return err
	}
	if _, err := c.WaitAuthorization(ctx, z.URI); err != nil {
		return fmt.Errorf("%s: %w", z.Identifier.Value, err)
	}
	return nil
}

// spread waits until a public resolver sees the record, or Wait.
func (p *Public) spread(ctx context.Context, host, value string) {
	wait := p.Wait
	if wait == 0 {
		wait = 20 * time.Second
	}
	r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, "1.1.1.1:53")
	}}
	until := time.Now().Add(2 * time.Minute)
	for time.Now().Before(until) {
		if txts, err := r.LookupTXT(ctx, host); err == nil && slices.Contains(txts, value) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
	select { // and a little more, for Let's Encrypt's own resolvers
	case <-ctx.Done():
	case <-time.After(wait):
	}
}
