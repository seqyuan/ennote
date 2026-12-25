package main

// LAN access policy for the gate: which bind addresses are allowed, under which
// explicit opt-ins, what counts as loopback, and which Host headers may reach the
// router. Kept apart from main.go so the startup wiring and the safety rules can
// be read (and tested) separately.

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type gateAccessInput struct {
	HomeDir          string
	Hostname         string
	TLSCert          string
	TLSKey           string
	TLSAutoGEN       string
	AllowLAN         string
	AllowInsecureLAN string
}

type gateAccess struct {
	Host         string
	TLS          bool
	TLSCert      string
	TLSKey       string
	InsecureLAN  bool
	SecureCookie bool
}

func (a gateAccess) Scheme() string {
	if a.TLS {
		return "https"
	}
	return "http"
}

// resolveGateAccess enforces the LAN safety policy: loopback is always allowed,
// while any non-loopback bind requires ENNOTE_ALLOW_LAN=1, an already-set local
// password, and either a TLS certificate pair or an explicit acknowledgment that
// traffic will be plaintext.
//
// The password precondition is what lets the host guard relax after setup: the
// only thing DNS rebinding could still win on a LAN-bound gate is the unclaimed
// /setup endpoint, and requiring a password before the bind removes that window
// entirely (see Gate.allowsHost).
func resolveGateAccess(input gateAccessInput) (gateAccess, error) {
	host := strings.TrimSpace(input.Hostname)
	if host == "" {
		return gateAccess{}, errors.New("ENNOTE_HOSTNAME must not be empty")
	}
	tlsConfigured := input.TLSCert != "" || input.TLSKey != ""
	if tlsConfigured && (input.TLSCert == "" || input.TLSKey == "") {
		return gateAccess{}, errors.New("ENNOTE_TLS_CERT and ENNOTE_TLS_KEY must be set together")
	}
	access := gateAccess{
		Host:         host,
		TLS:          tlsConfigured,
		TLSCert:      input.TLSCert,
		TLSKey:       input.TLSKey,
		SecureCookie: tlsConfigured,
	}
	if isLoopbackHost(host) {
		return access, nil
	}
	if input.AllowLAN != "1" {
		return gateAccess{}, fmt.Errorf("refusing to bind non-loopback host %q: set ENNOTE_ALLOW_LAN=1 to enable LAN access", host)
	}
	if !passwordConfigured(input.HomeDir) {
		return gateAccess{}, fmt.Errorf(
			"refusing LAN access on %q without a local password: run `ennote passwd`, or start on loopback and complete setup at /setup first", host)
	}
	if tlsConfigured {
		return access, nil
	}
	// `ennote start --lan`: no certificate supplied, so make one. Still TLS, still
	// a Secure cookie — the browser only warns about the issuer.
	if input.TLSAutoGEN == "1" {
		certPath, keyPath, err := ensureSelfSignedCert(input.HomeDir)
		if err != nil {
			return gateAccess{}, fmt.Errorf("generate LAN certificate: %w", err)
		}
		access.TLS = true
		access.TLSCert = certPath
		access.TLSKey = keyPath
		access.SecureCookie = true
		return access, nil
	}
	if input.AllowInsecureLAN != "1" {
		return gateAccess{}, fmt.Errorf("refusing plaintext LAN access on %q: set ENNOTE_TLS_CERT/ENNOTE_TLS_KEY for TLS, use `ennote start --lan` to generate a local certificate, or ENNOTE_ALLOW_INSECURE_LAN=1 to accept the risk", host)
	}
	access.InsecureLAN = true
	return access, nil
}

// isLoopbackHost mirrors isLoopbackHostname in bin/ennote.js: the CLI and the
// gate sit on the same loopback trust boundary, so both spellings have to agree
// on what counts as loopback. Keep the two implementations in sync.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	address := net.ParseIP(strings.Trim(host, "[]"))
	return address != nil && address.IsLoopback()
}

// passwordConfigured reports whether config/auth.json exists. A missing file is
// "not configured"; an unreadable one is treated the same way so a broken auth
// file can never open the LAN path.
func passwordConfigured(home string) bool {
	if home == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(home, "config", "auth.json"))
	return err == nil && !info.IsDir()
}

func isWildcardBindHost(host string) bool {
	address := net.ParseIP(strings.Trim(strings.TrimSpace(host), "[]"))
	return address != nil && address.IsUnspecified()
}

// logAccessPosture states what the chosen bind exposes. LAN is the default, so
// the warning is not an edge case: one shared password stands between the network
// and a runtime with shell/write tools, and the operator should see that said
// plainly at every start.
func logAccessPosture(access gateAccess, port string, extraHosts int) {
	if isWildcardBindHost(access.Host) {
		slog.Info("LAN access is on; any hostname works once a password is set",
			"host", access.Host, "extraHosts", extraHosts)
	}
	if !isLoopbackHost(access.Host) {
		slog.Warn("gate is reachable from the local network; the local password is the only access boundary",
			"host", access.Host, "port", port, "tls", access.TLS,
			"loopbackOnly", "ENNOTE_HOSTNAME=127.0.0.1")
	}
}

// hostGuard is the outermost layer: it rejects requests whose Host header cannot
// belong to a legitimate client, before CSRF and authentication run. CSRF only
// compares Origin to r.Host, and isLoopbackRequest only inspects RemoteAddr, so a
// DNS name rebound to 127.0.0.1 satisfies both; pinning Host closes that hole
// while the install is still unclaimed.
func (g *Gate) hostGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := normalizeHost(r.Host)
		// An unreadable auth file must fail closed: treat it as "no password yet"
		// rather than as permission to skip the guard.
		_, configured, authErr := g.authHash()
		if authErr != nil {
			configured = false
		}
		if g.allowsHost(host, configured) {
			next.ServeHTTP(w, r)
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": map[string]string{
				"code": "host_not_allowed",
				"message": fmt.Sprintf("host %q is not allowed before password setup; access via %s, or set ENNOTE_GATE_ALLOWED_HOSTS",
					host, g.accessURL()),
			},
		})
	})
}

// allowsHost accepts loopback names and any IP literal always, and — once a local
// password exists — any Host at all.
//
// Why the guard can relax after setup: rebinding an attacker domain to 127.0.0.1
// only ever bought two things, claiming an unpassworded install through /setup
// and riding the victim's session. The first is gone because a LAN bind now
// requires a password (resolveGateAccess) and /setup itself is loopback-only and
// single-shot. The second never worked: session cookies are host-only, so the
// rebound origin receives none, login is rate-limited per client IP, and CSRF
// still compares Origin to Host. What remains is a login page an attacker can
// already reach by IP, so demanding a hostname allowlist past that point only
// cost operators a startup parameter.
//
// Before setup the allowlist still applies, and IP literals stay allowed in both
// states: a browser only sends an IP literal as Host when the page origin is that
// same IP, so literals are not a rebinding surface, and always accepting them
// keeps a broken allowlist from locking the operator out of the gate.
func (g *Gate) allowsHost(host string, configured bool) bool {
	if host == "" {
		return false
	}
	if isLoopbackHost(host) || net.ParseIP(host) != nil {
		return true
	}
	if configured {
		return true
	}
	for _, allowed := range g.AllowedHosts {
		if host == allowed {
			return true
		}
	}
	return false
}

// accessURL is the address advertised when a Host is rejected. A wildcard bind
// has no reachable URL of its own, so it falls back to loopback.
func (g *Gate) accessURL() string {
	host := normalizeHost(g.BindHost)
	if host == "" || isWildcardBindHost(host) {
		host = "127.0.0.1"
	}
	scheme := "http"
	if g.SecureCookie {
		scheme = "https"
	}
	return scheme + "://" + net.JoinHostPort(host, g.Port)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func isLoopbackRequest(r *http.Request) bool {
	ip := net.ParseIP(clientIP(r))
	return ip != nil && ip.IsLoopback()
}

// normalizeHost reduces a Host header value or an allowlist entry to the bare
// lowercase hostname: the port is dropped, IPv6 brackets are removed and a
// trailing FQDN dot is ignored. Requests and configuration go through the same
// function so neither side can spell a host in a way the other misses.
func normalizeHost(hostport string) string {
	host := strings.TrimSpace(hostport)
	if host == "" {
		return ""
	}
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

// parseGateAllowedHosts reads ENNOTE_GATE_ALLOWED_HOSTS: a comma-separated list
// of DNS names that may appear in the Host header on top of loopback names and
// IP literals.
func parseGateAllowedHosts(raw string) []string {
	var hosts []string
	for _, entry := range strings.Split(raw, ",") {
		if host := normalizeHost(entry); host != "" {
			hosts = append(hosts, host)
		}
	}
	return hosts
}
