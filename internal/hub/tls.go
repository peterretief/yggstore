package hub

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/peterretief/yggstore/internal/atomicfile"
	"github.com/peterretief/yggstore/internal/groupca"
	"github.com/peterretief/yggstore/internal/peers"
)

// The box's certificate for its own network (docs/local-names.md): signed
// by the group's root, which the admin's machine holds, for the box's name
// under the group's .internal domain and its .local names, so webmail on
// the box's network opens over HTTPS on any device that trusts the group.
// The box keeps its key (tls/key.pem) and asks again a month before the
// certificate ends.

// TLS holds the box's certificate.
type TLS struct {
	Dir       string // the box's tls folder
	PeersPath string
	Self      string   // the box's overlay address
	Local     []string // its .local names, such as mail.local
	Client    *http.Client
	Logf      func(string, ...any)

	mu   sync.Mutex
	cert *tls.Certificate
	// The box's public names (a client's mail.example.org, given on the
	// admin's machine) and their Let's Encrypt certificate.
	public     *tls.Certificate
	publicFor  []string
	publicFail time.Time // the last failed try: Let's Encrypt limits retries
}

func (t *TLS) path(name string) string { return filepath.Join(t.Dir, name) }

// GetCertificate is for tls.Config: the box's certificate, once it has one.
func (t *TLS) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if hello != nil && t.public != nil {
		name := strings.ToLower(strings.TrimSuffix(hello.ServerName, "."))
		// The group's certificate only for the box's own names on its
		// network; anyone else (a phone through the relay that sent no
		// name, or another) gets the one every device trusts.
		groupName := t.cert != nil && t.cert.Leaf != nil && slices.Contains(t.cert.Leaf.DNSNames, name)
		if slices.Contains(t.publicFor, name) || !groupName {
			if !slices.Contains(t.publicFor, name) && t.Logf != nil && hello.Conn != nil {
				t.Logf("hub: TLS for %q (from %s): giving the public certificate", hello.ServerName, hello.Conn.RemoteAddr())
			}
			return t.public, nil
		}
	}
	if t.cert == nil {
		return nil, errors.New("no certificate from the group yet")
	}
	return t.cert, nil
}

// Root is the group's root certificate (PEM), once the box has it.
func (t *TLS) Root() ([]byte, error) { return os.ReadFile(t.path("root.pem")) }

// names are the names the box's certificate is for.
func (t *TLS) names(list []peers.Peer) []string {
	internal := peers.InternalDomain(list)
	var out []string
	for _, p := range list {
		if p.IP() == t.Self && !p.Gateway && internal != "" {
			out = append(out, strings.ToLower(p.Name)+"."+internal)
			break
		}
	}
	for _, l := range t.Local {
		if l = strings.ToLower(strings.TrimSuffix(l, ".")); l != "" && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

// Keep loads the box's certificate and keeps it current until ctx ends.
func (t *TLS) Keep(ctx context.Context) {
	t.load()
	for {
		wait := time.Hour
		if err := t.renew(ctx); err != nil {
			t.Logf("hub: certificate for this network: %v", err)
			wait = 10 * time.Minute
		}
		if err := t.renewPublic(ctx); err != nil {
			t.Logf("hub: public certificate: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (t *TLS) load() {
	cb, err1 := os.ReadFile(t.path("cert.pem"))
	kb, err2 := os.ReadFile(t.path("key.pem"))
	if err1 != nil || err2 != nil {
		return
	}
	pair, err := tls.X509KeyPair(cb, kb)
	if err != nil {
		return
	}
	t.mu.Lock()
	t.cert = &pair
	t.mu.Unlock()
}

// renew asks for a certificate if the box has none, it ends within a month,
// or its names changed.
func (t *TLS) renew(ctx context.Context) error {
	list, err := peers.Load(t.PeersPath)
	if err != nil {
		return err
	}
	names := t.names(list)
	if len(names) == 0 {
		return errors.New("this box isn't in the group's list yet")
	}
	if cb, err := os.ReadFile(t.path("cert.pem")); err == nil {
		if c, err := groupca.ParseCert(cb); err == nil && time.Until(c.NotAfter) > groupca.RenewAt && sameNames(c.DNSNames, names) {
			return nil
		}
	}
	key, err := t.key()
	if err != nil {
		return err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: names[0]}, DNSNames: names}, key)
	if err != nil {
		return err
	}
	csr := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
	var last error = errors.New("no admin's machine holds the group's root")
	for _, p := range list {
		if !p.Admin || p.Gateway {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		cert, root, err := groupca.Ask(cctx, t.Client, p.Addr, csr)
		cancel()
		if err != nil {
			last = err
			continue
		}
		if err := t.save(cert, root); err != nil {
			return err
		}
		t.Logf("hub: certificate for this network, signed by the group: %s", strings.Join(names, ", "))
		return nil
	}
	return last
}

// renewPublic keeps a Let's Encrypt certificate for the box's public
// names, as the admin's machine lists them: asked for when they change or
// the certificate ends within a month, and after a failure not for six
// hours.
func (t *TLS) renewPublic(ctx context.Context) error {
	list, err := peers.Load(t.PeersPath)
	if err != nil {
		return err
	}
	for _, p := range list {
		if !p.Admin || p.Gateway {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		names, err := groupca.PublicNames(cctx, t.Client, p.Addr)
		cancel()
		if err != nil {
			if strings.Contains(err.Error(), "404") {
				return nil // that node gives none
			}
			return err
		}
		if len(names) == 0 {
			t.mu.Lock()
			t.public, t.publicFor = nil, nil
			t.mu.Unlock()
			return nil
		}
		if pair, c := t.loadPublic(); c != nil && c.PublicKeyAlgorithm == x509.RSA && time.Until(c.NotAfter) > groupca.RenewAt && sameNames(c.DNSNames, names) {
			t.mu.Lock()
			t.public, t.publicFor = pair, names
			t.mu.Unlock()
			return nil
		}
		t.mu.Lock()
		recent := time.Since(t.publicFail) < 6*time.Hour
		t.mu.Unlock()
		if recent {
			return nil
		}
		err = t.askPublic(ctx, p.Addr, names)
		if err != nil {
			t.mu.Lock()
			t.publicFail = time.Now()
			t.mu.Unlock()
			return err
		}
		t.Logf("hub: public certificate from Let's Encrypt: %s", strings.Join(names, ", "))
		return nil
	}
	return nil
}

func (t *TLS) loadPublic() (*tls.Certificate, *x509.Certificate) {
	cb, err1 := os.ReadFile(t.path("public.pem"))
	kb, err2 := os.ReadFile(t.path("public-key.pem"))
	if err1 != nil || err2 != nil {
		return nil, nil
	}
	pair, err := tls.X509KeyPair(cb, kb)
	if err != nil {
		return nil, nil
	}
	c, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, nil
	}
	return &pair, c
}

func (t *TLS) askPublic(ctx context.Context, admin string, names []string) error {
	key, err := t.publicKey()
	if err != nil {
		return err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: names[0]}, DNSNames: names}, key)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()
	chain, err := groupca.AskPublic(cctx, t.Client, admin, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
	if err != nil {
		return err
	}
	kb, err := os.ReadFile(t.path("public-key.pem"))
	if err != nil {
		return err
	}
	pair, err := tls.X509KeyPair(chain, kb) // the box's key, or it's refused
	if err != nil {
		return err
	}
	c, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return err
	}
	if !sameNames(c.DNSNames, names) || time.Now().After(c.NotAfter) {
		return errors.New("the certificate given isn't for the names asked")
	}
	if err := atomicfile.Replace(t.path("public.pem"), chain, 0o644); err != nil {
		return err
	}
	t.mu.Lock()
	t.public, t.publicFor, t.publicFail = &pair, names, time.Time{}
	t.mu.Unlock()
	return nil
}

// publicKey is the box's key for its public certificate: RSA, so Let's
// Encrypt signs it on its RSA chain, which ends at ISRG Root X1, the root
// every phone and computer has (the ECDSA chain's newer roots are missing
// on some Android phones, and mail apps call that an invalid certificate).
func (t *TLS) publicKey() (*rsa.PrivateKey, error) {
	if kb, err := os.ReadFile(t.path("public-key.pem")); err == nil {
		if blk, _ := pem.Decode(kb); blk != nil {
			return x509.ParsePKCS1PrivateKey(blk.Bytes)
		}
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(t.Dir, 0o700); err != nil {
		return nil, err
	}
	return key, atomicfile.Replace(t.path("public-key.pem"), pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0o600)
}

func sameNames(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// key is the box's own key, made once.
func (t *TLS) key() (*ecdsa.PrivateKey, error) {
	if kb, err := os.ReadFile(t.path("key.pem")); err == nil {
		if blk, _ := pem.Decode(kb); blk != nil {
			return x509.ParseECPrivateKey(blk.Bytes)
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(t.Dir, 0o700); err != nil {
		return nil, err
	}
	return key, atomicfile.Replace(t.path("key.pem"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), 0o600)
}

// save keeps a new certificate after checking it is the group root's, for
// the box's key.
func (t *TLS) save(cert, root []byte) error {
	rc, err := groupca.ParseCert(root)
	if err != nil {
		return err
	}
	c, err := groupca.ParseCert(cert)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	pool.AddCert(rc)
	if _, err := c.Verify(x509.VerifyOptions{Roots: pool, DNSName: c.DNSNames[0]}); err != nil {
		return err
	}
	if old, err := os.ReadFile(t.path("root.pem")); err == nil && !bytes.Equal(old, root) {
		t.Logf("hub: the group's root has changed: devices need the new one (http://mail.local/group-root.crt)")
	}
	kb, err := os.ReadFile(t.path("key.pem"))
	if err != nil {
		return err
	}
	pair, err := tls.X509KeyPair(cert, kb)
	if err != nil {
		return err
	}
	if err := atomicfile.Replace(t.path("root.pem"), root, 0o644); err != nil {
		return err
	}
	if err := atomicfile.Replace(t.path("cert.pem"), cert, 0o644); err != nil {
		return err
	}
	t.mu.Lock()
	t.cert = &pair
	t.mu.Unlock()
	return nil
}

// RootPaths: the group's root, for devices on the box's network to
// download and trust. .crt is the form phones and Windows open; .pem the
// same in text.
const (
	RootCRTPath = "/group-root.crt"
	RootPEMPath = "/group-root.pem"
)

// ServeRoot answers RootPaths; false for any other request.
func (t *TLS) ServeRoot(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != RootCRTPath && r.URL.Path != RootPEMPath {
		return false
	}
	b, err := t.Root()
	if err != nil {
		http.Error(w, "This box hasn't got the group's certificate yet.", http.StatusNotFound)
		return true
	}
	if r.URL.Path == RootPEMPath {
		w.Header().Set("Content-Type", "application/x-pem-file")
		w.Write(b)
		return true
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		http.Error(w, "bad root", http.StatusInternalServerError)
		return true
	}
	w.Header().Set("Content-Type", "application/x-x509-ca-cert")
	w.Header().Set("Content-Disposition", `attachment; filename="group-root.crt"`)
	w.Write(blk.Bytes)
	return true
}
