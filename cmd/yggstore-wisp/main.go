// yggstore-wisp lets browser tabs (Linux in WebAssembly) peer with this
// box's Yggdrasil over a WebSocket, and reach nothing else. See
// internal/wisp and docs/wisp.md.
//
//	yggstore-wisp -listen 127.0.0.1:7495 -to 127.0.0.1:14416 -tokens /etc/yggstore/wisp.tokens
//
// The tokens file has one token per line (# for notes); a tab connects to
// wss://NAME/wisp/TOKEN/. It is read again when it changes.
package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/peterretief/yggstore/internal/wisp"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:7495", "where the WebSocket answers (the Cloudflare tunnel points here)")
	to := flag.String("to", "127.0.0.1:14416", "this box's Yggdrasil listener, the only place a tab may reach")
	tokensPath := flag.String("tokens", "/etc/yggstore/wisp.tokens", "the tokens let in, one per line")
	www := flag.String("www", "", "a folder of pages to serve at /, such as the page that boots a tab (www/ beside this file)")
	flag.Parse()

	var (
		mu     sync.Mutex
		tokens []string
		mod    time.Time
	)
	load := func() []string {
		mu.Lock()
		defer mu.Unlock()
		fi, err := os.Stat(*tokensPath)
		if err != nil {
			tokens = nil
			return nil
		}
		if fi.ModTime().Equal(mod) {
			return tokens
		}
		b, err := os.ReadFile(*tokensPath)
		if err != nil {
			return tokens
		}
		tokens = tokens[:0:0]
		for _, l := range strings.Split(string(b), "\n") {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
				t, _, _ := strings.Cut(l, " ")
				if len(t) >= 16 {
					tokens = append(tokens, t)
				}
			}
		}
		mod = fi.ModTime()
		return tokens
	}
	if len(load()) == 0 {
		log.Printf("no tokens in %s yet: nobody gets in", *tokensPath)
	}
	s := &wisp.Server{Target: *to, Tokens: func(t string) bool { return wisp.TokenList(load())(t) }}
	if *www != "" {
		s.Pages = http.FileServer(http.Dir(*www))
	}
	log.Printf("wisp on %s, to %s only", *listen, *to)
	srv := &http.Server{Addr: *listen, Handler: s, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
