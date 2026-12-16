package main

import (
	"log"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
)

// startProfiling serves Go's profiles when YGGSTORE_PPROF names a loopback
// address (such as 127.0.0.1:6060), to find out what a running program
// spends its time on. Off unless set; never on a non-loopback address.
func startProfiling() {
	addr := os.Getenv("YGGSTORE_PPROF")
	if addr == "" {
		return
	}
	host, _, err := net.SplitHostPort(addr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		log.Printf("YGGSTORE_PPROF=%q: profiles are only served on a loopback address", addr)
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	go func() {
		log.Printf("profiles on http://%s/debug/pprof/", addr)
		log.Print(http.ListenAndServe(addr, mux))
	}()
}
