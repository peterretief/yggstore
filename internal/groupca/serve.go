package groupca

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/peterretief/yggstore/internal/peers"
)

// On the node API of the machine that holds the root (an admin's):
//
//	GET  /v1/ca/root  the root certificate, to any member
//	POST /v1/ca/sign  a box's certificate request (PEM) → its certificate
//
// A box may have certificates only for its own name under the group's
// .internal domain and for .local names, which are only ever answered on
// its own network.
const (
	RootPath   = "/v1/ca/root"
	SignPath   = "/v1/ca/sign"
	PublicPath = "/v1/ca/public" // GET: the box's public names; POST: a request → a Let's Encrypt chain
)

// Service answers boxes' requests with CA's root.
type Service struct {
	CA     *CA
	Public *Public // nil: no public certificates
	Peers  func() []peers.Peer
	Logf   func(string, ...any)

	mu    sync.Mutex
	asked map[string][]time.Time
}

// BoxNames says whether box may have a certificate for name.
func BoxNames(list []peers.Peer, box string) func(string) bool {
	internal := peers.InternalDomain(list)
	return func(name string) bool {
		name = strings.ToLower(strings.TrimSuffix(name, "."))
		if label, ok := strings.CutSuffix(name, ".local"); ok {
			return label != "" && !strings.Contains(label, ".")
		}
		return internal != "" && strings.EqualFold(name, box+"."+internal)
	}
}

// Serve answers the CA's requests; false for any other request.
func (s *Service) Serve(w http.ResponseWriter, r *http.Request, caller string) bool {
	switch {
	case r.URL.Path == RootPath && r.Method == http.MethodGet:
		b, err := s.CA.RootPEM()
		if err != nil {
			http.Error(w, "this node holds no group root", http.StatusNotFound)
			return true
		}
		w.Header().Set("Content-Type", "application/x-pem-file")
		w.Write(b)
		return true
	case r.URL.Path == PublicPath && (r.Method == http.MethodGet || r.Method == http.MethodPost):
		box, ok := s.box(w, caller)
		if !ok {
			return true
		}
		if s.Public == nil {
			http.Error(w, "this node gives no public certificates", http.StatusNotFound)
			return true
		}
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(append([]string{}, s.Public.For(box.Name)...))
			return true
		}
		if !s.allow(caller) {
			http.Error(w, "too many requests; try again later", http.StatusTooManyRequests)
			return true
		}
		csr, err := io.ReadAll(io.LimitReader(r.Body, 8<<10))
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return true
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
		defer cancel()
		chain, err := s.Public.Issue(ctx, box.Name, csr)
		if err != nil {
			if s.Logf != nil {
				s.Logf("groupca: no public certificate for %s: %v", box.Name, err)
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return true
		}
		w.Header().Set("Content-Type", "application/x-pem-file")
		w.Write(chain)
		return true
	case r.URL.Path == SignPath && r.Method == http.MethodPost:
		box, ok := s.box(w, caller)
		if !ok {
			return true
		}
		if !s.allow(caller) {
			http.Error(w, "too many requests; try again later", http.StatusTooManyRequests)
			return true
		}
		csr, err := io.ReadAll(io.LimitReader(r.Body, 8<<10))
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return true
		}
		cert, err := s.CA.Sign(csr, BoxNames(s.Peers(), box.Name))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return true
		}
		if s.Logf != nil {
			s.Logf("groupca: signed a certificate for %s", box.Name)
		}
		w.Header().Set("Content-Type", "application/x-pem-file")
		w.Write(cert)
		return true
	}
	return false
}

// box is the group's box asking; if none, it answers so.
func (s *Service) box(w http.ResponseWriter, caller string) (peers.Peer, bool) {
	for _, p := range s.Peers() {
		if p.IP() == caller && !p.Gateway {
			return p, true
		}
	}
	http.Error(w, "only the group's boxes get certificates", http.StatusForbidden)
	return peers.Peer{}, false
}

// PublicNames asks the node at addr which public names are this box's.
func PublicNames(ctx context.Context, c *http.Client, addr string) ([]string, error) {
	b, err := call(ctx, c, http.MethodGet, "http://"+addr+PublicPath, nil)
	if err != nil {
		return nil, err
	}
	var names []string
	return names, json.Unmarshal(b, &names)
}

// AskPublic sends a box's request for its public names to the node at
// addr, and returns the chain (PEM).
func AskPublic(ctx context.Context, c *http.Client, addr string, csrPEM []byte) ([]byte, error) {
	return call(ctx, c, http.MethodPost, "http://"+addr+PublicPath, csrPEM)
}

// allow lets each box ask 10 times an hour.
func (s *Service) allow(caller string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.asked == nil {
		s.asked = map[string][]time.Time{}
	}
	keep := s.asked[caller][:0]
	for _, t := range s.asked[caller] {
		if time.Since(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	if len(keep) >= 10 {
		s.asked[caller] = keep
		return false
	}
	s.asked[caller] = append(keep, time.Now())
	return true
}

// Ask sends a box's certificate request to the node at addr (host:port),
// and returns the certificate and the root that signed it.
func Ask(ctx context.Context, c *http.Client, addr string, csrPEM []byte) (cert, root []byte, err error) {
	if cert, err = call(ctx, c, http.MethodPost, "http://"+addr+SignPath, csrPEM); err != nil {
		return nil, nil, err
	}
	if root, err = call(ctx, c, http.MethodGet, "http://"+addr+RootPath, nil); err != nil {
		return nil, nil, err
	}
	return cert, root, nil
}

func call(ctx context.Context, c *http.Client, method, url string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return b, nil
}
