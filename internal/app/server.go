package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Hello-CTF/NexTerm/internal/applog"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"reflect"
	"time"
)

// transportCloseTimeout bounds how long shutdown waits for open WebSockets to
// finish their going-away close handshake before they are dropped.
var transportCloseTimeout = 10 * time.Second

type ServeConfig struct {
	Listen         string
	WebRoot        string
	SyncOnly       bool
	Auth           string
	Static         http.Handler
	Transport      http.Handler
	CloseTransport func(context.Context) error
	Stderr         io.Writer
	// RequireVault makes /healthz report unavailable (503) while the vault is locked.
	RequireVault bool

	// Listener replaces the listener opened for Listen; nil keeps ListenAndServe behavior.
	Listener net.Listener
	// ReadIdleTimeout and WriteIdleTimeout bound request-body and response-write stalls; zero uses one minute.
	ReadIdleTimeout  time.Duration
	WriteIdleTimeout time.Duration
}

// HealthSummary is the /healthz payload every caller may read: fleet agents check
// ok and service, and clients read version for one-line agent install commands.
type HealthSummary struct {
	OK      bool   `json:"ok"`
	Service string `json:"service"`
	Version string `json:"version"`
}

type Health struct {
	OK        bool             `json:"ok"`
	Service   string           `json:"service"`
	Version   string           `json:"version"`
	SyncOnly  bool             `json:"syncOnly"`
	Commands  int              `json:"commands"`
	WebRoot   *string          `json:"webRoot"`
	Vault     any              `json:"vault"`
	Retention *RetentionHealth `json:"retention"`
}

func (a *Application) Serve(ctx context.Context, config ServeConfig) (returnErr error) {
	if err := ValidateListenAddress(config.Listen); err != nil {
		return err
	}
	if err := a.Start(ctx); err != nil {
		return err
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		returnErr = errors.Join(returnErr, a.Shutdown(shutdownCtx))
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.serveHealth(config))
	mux.HandleFunc("GET /livez", a.serveLive)
	if !config.SyncOnly && config.Static != nil {
		mux.Handle("/", config.Static)
	}

	handler := config.Transport
	transportClosed := false
	closeTransport := func() error {
		if transportClosed || config.Transport == nil || config.CloseTransport == nil {
			return nil
		}
		transportClosed = true
		closeCtx, cancel := context.WithTimeout(context.Background(), transportCloseTimeout)
		defer cancel()
		return config.CloseTransport(closeCtx)
	}
	if handler == nil {
		if !config.SyncOnly {
			return fmt.Errorf("full server mode requires the server transport stack")
		}
		handler = mux
	} else {
		defer func() { returnErr = errors.Join(returnErr, closeTransport()) }()
	}
	if config.Stderr == nil {
		config.Stderr = os.Stderr
	}
	WarnIfExposed(a.logger, config.Stderr, config.Listen, config.SyncOnly, config.Auth)
	requestBase, cancelRequests := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRequests()
	readIdle, writeIdle := config.ReadIdleTimeout, config.WriteIdleTimeout
	if readIdle <= 0 {
		readIdle = defaultRequestReadIdleTimeout
	}
	if writeIdle <= 0 {
		writeIdle = defaultRequestWriteIdleTimeout
	}
	server := &http.Server{
		Addr:              config.Listen,
		Handler:           withRequestTimeouts(readIdle, writeIdle, handler),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// net/http reports accept failures, handler panics and protocol misuse here; keep them in the app log.
		ErrorLog: applog.LibraryLog(a.logger.With("component", "http"), slog.LevelWarn),
		// Requests outlive ctx until the transport has closed its WebSockets: a hijacked connection whose read
		// context is cancelled is dropped without a close frame, so the going-away close would never arrive.
		BaseContext: func(net.Listener) context.Context {
			return requestBase
		},
	}
	serveResult := make(chan error, 1)
	go func() {
		if config.Listener != nil {
			serveResult <- server.Serve(config.Listener)
			return
		}
		serveResult <- server.ListenAndServe()
	}()

	select {
	case err := <-serveResult:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		transportErr := closeTransport()
		cancelRequests()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		shutdownErr := errors.Join(transportErr, server.Shutdown(shutdownCtx))
		serveErr := <-serveResult
		if errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil
		}
		return errors.Join(shutdownErr, serveErr)
	}
}

// serveHealth is the readiness probe of the transport-less sync-only mux.
func (a *Application) serveHealth(config ServeConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		health := a.health(r.Context(), config)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if !health.OK {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		if !directLoopbackPeer(r) {
			_ = json.NewEncoder(w).Encode(HealthSummary{OK: health.OK, Service: health.Service, Version: health.Version})
			return
		}
		_ = json.NewEncoder(w).Encode(health)
	}
}

func (a *Application) serveLive(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(HealthSummary{OK: true, Service: "nexterm-server", Version: a.version})
}

func (a *Application) health(ctx context.Context, config ServeConfig) Health {
	var webRoot *string
	if config.Static != nil && config.WebRoot != "" {
		webRoot = &config.WebRoot
	}
	var vault any
	if a.vaultStatus != nil {
		status, err := a.vaultStatus(ctx)
		if err != nil {
			a.logger.Warn("vault status unavailable", "error", err)
		} else {
			vault = status
		}
	}
	var retention *RetentionHealth
	if a.retentionStatus != nil {
		status, err := a.retentionStatus(ctx)
		retention = &status
		if err != nil {
			a.logger.Warn("retention status unavailable", "error", err)
			if retention.LastError == "" {
				retention.LastError = err.Error()
			}
		}
	}
	commands := a.Dispatcher.Len()
	return Health{
		OK: !config.RequireVault || VaultUnlocked(vault), Service: "nexterm-server", Version: a.version, SyncOnly: config.SyncOnly,
		Commands: commands, WebRoot: webRoot, Vault: vault, Retention: retention,
	}
}

// VaultUnlocked reports whether a vault status value (vault.Status or a pointer to it) describes an unlocked vault.
// It matches an interface so this package does not import internal/vault, which would make vault's own tests
// (which reach this package through internal/upgrade) an import cycle.
func VaultUnlocked(status any) bool {
	unlocked, ok := status.(interface{ IsUnlocked() bool })
	if !ok {
		return false
	}
	if value := reflect.ValueOf(status); value.Kind() == reflect.Pointer && value.IsNil() {
		return false
	}
	return unlocked.IsUnlocked()
}

// directLoopbackPeer reports a loopback peer that did not relay another caller.
func directLoopbackPeer(r *http.Request) bool {
	if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Forwarded") != "" || r.Header.Get("X-Real-IP") != "" {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func LoopbackListen(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func WarnIfExposed(logger *slog.Logger, stderr io.Writer, address string, syncOnly bool, auth string) {
	if LoopbackListen(address) {
		return
	}
	mode := auth
	// On a non-loopback listen, loopback equals on, consistent with the server-side effectiveAuthMode.
	if mode == AuthLoopback {
		mode = AuthOn
	}

	var detail string
	switch {
	case syncOnly && mode == AuthOff:
		detail = msg.T("onlyServer mode (--auth=off): account features are disabled, the sync endpoint rejects all requests, and only /healthz remains available. Restrict peer addresses with a firewall, or use --auth=on instead.")
	case syncOnly:
		detail = msg.T("onlyServer mode: only account sign-in and sync endpoints are served; anyone who can reach this port and holds an account session can sync the asset library (encrypted on the client; the server stores only ciphertext). Restrict peer addresses with a firewall.")
	case mode == AuthPlatform:
		detail = msg.T("Platform-managed access control (--auth=platform): only requests carrying the header for NEXTERM_GATEWAY_AUTH (injected by the upstream gateway) are allowed, and all others are rejected; the first user to arrive through the gateway becomes the platform owner, and this mode does not use an initialization code. Make sure this listening port is reachable only by the upstream gateway.")
	case mode == AuthOff:
		detail = msg.T("Full edition access control is off (--auth=off): /rpc, /ws and /files/blob require no session, and anyone who can reach this port can operate the server; account and administrator routes stay disabled. Restrict source addresses with a firewall immediately, or use --auth=on instead.")
	default:
		detail = msg.T("The full edition has access control enabled: /rpc, /ws and /files/blob require an account session (use after signing in in a browser), while /healthz and the static page assets remain public. For public deployments, a TLS reverse proxy is still recommended, along with a firewall restricting source addresses.")
	}
	if logger != nil {
		logger.Warn("HTTP server is listening on a non-loopback address", "listen", address, "syncOnly", syncOnly, "auth", mode, "risk", detail)
	}
	if stderr != nil {
		_, _ = fmt.Fprintf(stderr, "WARNING: NexTerm is listening on non-loopback address %s. %s\n", address, detail)
	}
}
