package main

import (
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/reach"
)

var startupPage startingHandler

type startingHandler struct {
	away      atomic.Pointer[time.Time]
	current   atomic.Pointer[http.Handler]
	preparing atomic.Bool
	waiting   atomic.Bool
	release   atomic.Pointer[string]
}

func (h *startingHandler) publish(next http.Handler) { h.current.Store(&next) }

func (h *startingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if next := h.current.Load(); next != nil {
		(*next).ServeHTTP(w, r)
		return
	}
	hdr := w.Header()
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("Content-Type", "application/json")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	hdr.Set("Referrer-Policy", "no-referrer")
	hdr.Set("X-Frame-Options", "DENY")
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	if h.serveReach(w, r, read) {
		return
	}
	if read && r.URL.Path == "/health" {
		_, _ = io.WriteString(w, `{"status":"ok"}`)
		return
	}
	hdr.Set("Retry-After", "2")
	body := `{"code":"starting","error":"pg_sage is starting. Try again shortly."}`
	switch {
	case read && r.URL.Path == "/ready":
		body = `{"status":"starting","checks":{"control_db":"starting"}}`
	case read && r.URL.Path == "/":
		hdr.Set("Content-Type", "text/html; charset=utf-8")
		text := "Connecting to the database."
		if h.preparing.Load() {
			text = "The first start can take a minute while pg_sage prepares its tables."
		}
		if h.waiting.Load() {
			text = "pg_sage cannot reach the database that holds its logins. It will retry automatically."
		}
		if version := h.release.Load(); version != nil {
			text = "This pg_sage is older than its data. Install version " + *version + " or newer."
		}
		body = `<!doctype html><html lang="en"><meta charset="utf-8">` +
			`<meta http-equiv="refresh" content="2"><title>pg_sage is starting</title>` +
			`<main><h1>pg_sage is starting</h1><p>` + text +
			`</p><p>This page refreshes automatically.</p></main>`
	}
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, body)
}

func bindAPIOrExit() {
	addr := cfg.API.ListenAddr
	if addr == "" {
		addr = config.DefaultAPIListenAddr
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) {
			logError("startup", "%s is already in use. Choose another address with "+
				"--api-addr 127.0.0.1:8081 or SAGE_API_ADDR.", addr)
		} else {
			logError("startup", "cannot listen at %s: %v. Check --api-addr or SAGE_API_ADDR.", addr, err)
		}
		os.Exit(1)
	}
	apiServer = &http.Server{
		Addr: addr, Handler: &startupPage, Protocols: apiHTTPProtocols(),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 60 * time.Second, IdleTimeout: 120 * time.Second,
	}
	logInfo("api", "%s", apiListenLog(addr, apiTLS))
	go func() {
		if err := listenAPI(apiServer, apiTLS, listener); err != nil &&
			!errors.Is(err, http.ErrServerClosed) {
			logError("api", "server error: %v", err)
			os.Exit(1)
		}
	}()
}

func logAPIReady(addr string) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		logInfo("api", "ready")
		return
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "localhost"
	}
	scheme := "http"
	if apiTLS != nil {
		scheme = "https"
	}
	suffix := ""
	if reach.InContainer() {
		suffix = " (or the port you published)"
	}
	logInfo("api", "ready. Open %s://%s%s to sign in.", scheme, net.JoinHostPort(host, port), suffix)
}
