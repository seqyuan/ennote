package main

// LAN access policy for the gate: which bind addresses are allowed, under which
// explicit opt-ins, and what counts as loopback. Kept apart from main.go so the
// startup wiring and the safety rules can be read (and tested) separately.

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

type gateAccessInput struct {
	HomeDir          string
	Hostname         string
	TLSCert          string
	TLSKey           string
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
	if input.AllowInsecureLAN != "1" {
		return gateAccess{}, fmt.Errorf("refusing plaintext LAN access on %q: set ENNOTE_TLS_CERT/ENNOTE_TLS_KEY for TLS, or ENNOTE_ALLOW_INSECURE_LAN=1 to accept the risk", host)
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
