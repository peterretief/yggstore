// Package groupca is the group's own certificate authority (docs/local-names.md):
// a root that the group's members' devices trust, which signs certificates
// for names on boxes' own networks, so pages there open over HTTPS with no
// internet and no outside authority. The root is limited, for good, to the
// group's own names: its .internal domain, .local names, and the group's
// domain. It can't vouch for anyone else's site, even on a device that
// trusts it.
package groupca

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/peterretief/yggstore/internal/atomicfile"
)

// Lifetimes: the root lasts ten years; what it signs, 90 days, renewed by
// the box a month before it ends.
const (
	RootLife = 10 * 365 * 24 * time.Hour
	CertLife = 90 * 24 * time.Hour
	RenewAt  = 30 * 24 * time.Hour
)

// CA is the root, kept in Dir as root.pem and root.key (private).
type CA struct {
	Dir string

	mu   sync.Mutex
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func (c *CA) certPath() string { return filepath.Join(c.Dir, "root.pem") }
func (c *CA) keyPath() string  { return filepath.Join(c.Dir, "root.key") }

// Permitted are the names a group's root may sign: under its .internal
// domain, .local names on a box's network, and under the group's domain.
func Permitted(internal, domain string) []string {
	var out []string
	for _, d := range []string{internal, "local", domain} {
		if d = strings.ToLower(strings.Trim(d, ". ")); d != "" {
			out = append(out, d)
		}
	}
	return out
}

// Init makes the root if there isn't one, limited to permitted names. It
// reports whether it made one.
func (c *CA) Init(name string, permitted []string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := os.Stat(c.certPath()); err == nil {
		return false, c.loadLocked()
	}
	if len(permitted) == 0 {
		return false, errors.New("the root needs the group's names to be limited to")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return false, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:                serial(),
		Subject:                     pkix.Name{CommonName: name, Organization: []string{"yggstore group"}},
		NotBefore:                   now.Add(-time.Hour),
		NotAfter:                    now.Add(RootLife),
		IsCA:                        true,
		BasicConstraintsValid:       true,
		MaxPathLenZero:              true,
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         permitted,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return false, err
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return false, err
	}
	if err := atomicfile.Replace(c.keyPath(), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600); err != nil {
		return false, err
	}
	if err := atomicfile.Replace(c.certPath(), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return false, err
	}
	return true, c.loadLocked()
}

func (c *CA) loadLocked() error {
	cb, err := os.ReadFile(c.certPath())
	if err != nil {
		return err
	}
	cert, err := ParseCert(cb)
	if err != nil {
		return err
	}
	kb, err := os.ReadFile(c.keyPath())
	if err != nil {
		return err
	}
	blk, _ := pem.Decode(kb)
	if blk == nil {
		return errors.New("root.key isn't a key")
	}
	key, err := x509.ParseECPrivateKey(blk.Bytes)
	if err != nil {
		return err
	}
	c.cert, c.key = cert, key
	return nil
}

func (c *CA) load() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cert != nil {
		return nil
	}
	return c.loadLocked()
}

// Exists says whether the root has been made.
func (c *CA) Exists() bool {
	_, err := os.Stat(c.certPath())
	return err == nil
}

// RootPEM is the root certificate, for devices to trust.
func (c *CA) RootPEM() ([]byte, error) { return os.ReadFile(c.certPath()) }

// Sign signs csr (PEM) for its names, each of which allowed must accept and
// the root must be permitted to sign.
func (c *CA) Sign(csrPEM []byte, allowed func(name string) bool) ([]byte, error) {
	if err := c.load(); err != nil {
		return nil, fmt.Errorf("no group root here: %w", err)
	}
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
	if len(csr.DNSNames) == 0 || len(csr.DNSNames) > 20 || len(csr.IPAddresses)+len(csr.EmailAddresses)+len(csr.URIs) > 0 {
		return nil, errors.New("ask for 1 to 20 names, and nothing else")
	}
	for _, n := range csr.DNSNames {
		if !permits(c.cert.PermittedDNSDomains, n) {
			return nil, fmt.Errorf("%s isn't one of the group's names", n)
		}
		if allowed != nil && !allowed(strings.ToLower(n)) {
			return nil, fmt.Errorf("%s isn't yours", n)
		}
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: csr.DNSNames[0]},
		DNSNames:     csr.DNSNames,
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(CertLife),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.cert, csr.PublicKey, c.key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}

// permits says whether name is one of domains or under one of them.
func permits(domains []string, name string) bool {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if strings.Contains(name, "*") {
		return false
	}
	for _, d := range domains {
		if name == d || strings.HasSuffix(name, "."+d) {
			return true
		}
	}
	return false
}

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	return n
}

// ParseCert reads the first certificate in PEM.
func ParseCert(b []byte) (*x509.Certificate, error) {
	blk, _ := pem.Decode(b)
	if blk == nil || blk.Type != "CERTIFICATE" {
		return nil, errors.New("not a certificate")
	}
	return x509.ParseCertificate(blk.Bytes)
}

// Fingerprint is a certificate's SHA-256, as devices show it, in pairs of
// hex digits.
func Fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	var b bytes.Buffer
	for i := 0; i < len(h); i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(h[i : i+2])
	}
	return b.String()
}
