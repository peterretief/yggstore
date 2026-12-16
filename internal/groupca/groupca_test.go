package groupca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peterretief/yggstore/internal/peers"
)

func csrFor(t *testing.T, names ...string) []byte {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: names[0]}, DNSNames: names}, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

func TestRootAndSign(t *testing.T) {
	ca := &CA{Dir: t.TempDir()}
	made, err := ca.Init("group root", Permitted("group.internal", "group.example"))
	if err != nil || !made {
		t.Fatal(made, err)
	}
	if made, err := (&CA{Dir: ca.Dir}).Init("again", []string{"x"}); err != nil || made {
		t.Fatal("a second root over the first", made, err)
	}
	rootPEM, _ := ca.RootPEM()
	root, _ := ParseCert(rootPEM)
	if !root.IsCA || !root.PermittedDNSDomainsCritical || strings.Join(root.PermittedDNSDomains, " ") != "group.internal local group.example" {
		t.Fatalf("root: %v %v", root.IsCA, root.PermittedDNSDomains)
	}
	if time.Until(root.NotAfter) < 9*365*24*time.Hour {
		t.Fatal("root too short")
	}
	certPEM, err := ca.Sign(csrFor(t, "localbox-004.group.internal", "mail.local"), nil)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := ParseCert(certPEM)
	pool := x509.NewCertPool()
	pool.AddCert(root)
	for _, n := range []string{"localbox-004.group.internal", "mail.local"} {
		if _, err := cert.Verify(x509.VerifyOptions{Roots: pool, DNSName: n}); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
	}
	if d := time.Until(cert.NotAfter); d > CertLife || d < CertLife-2*time.Hour {
		t.Fatal("lifetime", d)
	}
	// Nothing outside the group's names, even asked for.
	for _, bad := range [][]string{{"example.org"}, {"mail.local", "bank.example.com"}, {"*.group.internal"}, {"group.internal.evil.com"}} {
		if _, err := ca.Sign(csrFor(t, bad...), nil); err == nil {
			t.Errorf("signed %v", bad)
		}
	}
	// And only what the caller may have.
	if _, err := ca.Sign(csrFor(t, "localbox-006.group.internal"), func(n string) bool { return n == "mail.local" }); err == nil {
		t.Error("signed another box's name")
	}
	if !strings.Contains(Fingerprint(root), ":") || len(Fingerprint(root)) != 95 {
		t.Fatal(Fingerprint(root))
	}
}

func TestBoxNames(t *testing.T) {
	list := []peers.Peer{{Name: "admin", Addr: "[200::1]:9", Admin: true, Domain: "group.example"}, {Name: "localbox-004", Addr: "[200::4]:9"}}
	may := BoxNames(list, "localbox-004")
	for n, want := range map[string]bool{
		"localbox-004.group.internal": true, "LocalBox-004.group.internal.": true, "mail.local": true, "localbox-004.local": true,
		"localbox-006.group.internal": false, "x.y.local": false, ".local": false, "group.example": false, "www.group.example": false,
	} {
		if may(n) != want {
			t.Errorf("%s: %v", n, !want)
		}
	}
}

// A box asks the admin's node; anyone else is turned away.
func TestService(t *testing.T) {
	ca := &CA{Dir: t.TempDir()}
	ca.Init("group root", Permitted("group.internal", "group.example"))
	list := []peers.Peer{{Name: "admin", Addr: "[200::1]:9", Admin: true, Domain: "group.example"}, {Name: "localbox-004", Addr: "[200::4]:9"}, {Name: "gw", Addr: "[200::9]:9", Gateway: true}}
	s := &Service{CA: ca, Peers: func() []peers.Peer { return list }}
	caller := "200::4"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.Serve(w, r, caller) {
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	cert, root, err := Ask(t.Context(), srv.Client(), addr, csrFor(t, "localbox-004.group.internal", "mail.local"))
	if err != nil || len(cert) == 0 || len(root) == 0 {
		t.Fatal(err)
	}
	if _, _, err := Ask(t.Context(), srv.Client(), addr, csrFor(t, "localbox-006.group.internal")); err == nil {
		t.Fatal("got another box's name")
	}
	for _, who := range []string{"200::9", "200::77"} {
		caller = who
		if _, _, err := Ask(t.Context(), srv.Client(), addr, csrFor(t, "mail.local")); err == nil || !strings.Contains(err.Error(), "403") {
			t.Fatalf("%s: %v", who, err)
		}
	}
	caller = "200::4"
	for range 10 {
		Ask(t.Context(), srv.Client(), addr, csrFor(t, "mail.local"))
	}
	if _, _, err := Ask(t.Context(), srv.Client(), addr, csrFor(t, "mail.local")); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatal("no limit:", err)
	}
}

// The limits are in the root itself: even a certificate signed by hand,
// outside Sign, for someone else's site isn't accepted.
func TestRootLimitsHold(t *testing.T) {
	ca := &CA{Dir: t.TempDir()}
	ca.Init("group root", Permitted("group.internal", "group.example"))
	if err := ca.load(); err != nil {
		t.Fatal(err)
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{CommonName: "bank.example.com"}, DNSNames: []string{"bank.example.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: "bank.example.com"}); err == nil {
		t.Fatal("the root vouched for someone else's site")
	}
}
