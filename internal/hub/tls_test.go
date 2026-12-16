package hub

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peterretief/yggstore/internal/groupca"
	"github.com/peterretief/yggstore/internal/peers"
)

// A box gets its certificate from the admin's node, keeps it, and serves
// HTTPS with it that a device trusting the group's root accepts.
func TestBoxCertificate(t *testing.T) {
	ca := &groupca.CA{Dir: t.TempDir()}
	ca.Init("group root", groupca.Permitted("group.internal", "group.example"))
	var list []peers.Peer
	svc := &groupca.Service{CA: ca, Peers: func() []peers.Peer { return list }}
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !svc.Serve(w, r, "200::4") { // as the overlay would say: the box asks
			http.NotFound(w, r)
		}
	}))
	defer admin.Close()
	list = []peers.Peer{
		{Name: "admin", Addr: strings.TrimPrefix(admin.URL, "http://"), Admin: true, Domain: "group.example"},
		{Name: "localbox-004", Addr: "[200::4]:9"},
	}
	dir := t.TempDir()
	pp := filepath.Join(dir, "peers.json")
	b, _ := json.Marshal(list)
	os.WriteFile(pp, b, 0o600)

	box := &TLS{Dir: filepath.Join(dir, "tls"), PeersPath: pp, Self: "200::4", Local: []string{"mail.local"}, Client: admin.Client(), Logf: t.Logf}
	if _, err := box.GetCertificate(nil); err == nil {
		t.Fatal("a certificate before asking")
	}
	if err := box.renew(t.Context()); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(filepath.Join(box.Dir, "cert.pem"))
	if err := box.renew(t.Context()); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(filepath.Join(box.Dir, "cert.pem")); string(again) != string(first) {
		t.Fatal("asked again with a good certificate")
	}
	if fi, _ := os.Stat(filepath.Join(box.Dir, "key.pem")); fi.Mode().Perm() != 0o600 {
		t.Fatal("key not private")
	}
	// A restarted box has it at once.
	again := &TLS{Dir: box.Dir, PeersPath: pp, Self: "200::4", Logf: t.Logf}
	again.load()
	if _, err := again.GetCertificate(nil); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if box.ServeRoot(w, r) {
			return
		}
		io.WriteString(w, "webmail")
	}))
	srv.TLS = &tls.Config{GetCertificate: box.GetCertificate}
	srv.StartTLS()
	defer srv.Close()
	rootPEM, _ := ca.RootPEM()
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(rootPEM)
	for _, name := range []string{"localbox-004.group.internal", "mail.local"} {
		c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: name}}}
		resp, err := c.Get(srv.URL + "/webmail")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(body) != "webmail" {
			t.Fatal(string(body))
		}
	}
	// A device that doesn't trust the group gets a warning, not the page.
	if _, err := (&http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{ServerName: "mail.local"}}}).Get(srv.URL); err == nil {
		t.Fatal("trusted without the group's root")
	}
	// The root, for devices to download.
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "mail.local"}}}
	resp, err := c.Get(srv.URL + RootCRTPath)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if rc, err := x509.ParseCertificate(der); err != nil || !rc.IsCA {
		t.Fatal("root download:", err)
	}
}

// Outlook asking for a public name gets the Let's Encrypt certificate;
// anything else gets the group's.
func TestPublicByName(t *testing.T) {
	group, public := &tls.Certificate{Leaf: &x509.Certificate{DNSNames: []string{"mail.local", "box.g.internal"}}}, &tls.Certificate{}
	tl := &TLS{cert: group, public: public, publicFor: []string{"mail.ngo.example"}}
	for name, want := range map[string]*tls.Certificate{"mail.ngo.example": public, "MAIL.NGO.EXAMPLE": public, "mail.local": group, "box.g.internal": group, "": public, "102.211.207.203": public} {
		if got, _ := tl.GetCertificate(&tls.ClientHelloInfo{ServerName: name}); got != want {
			t.Errorf("%q: wrong certificate", name)
		}
	}
}
