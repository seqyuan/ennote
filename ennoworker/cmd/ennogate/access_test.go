package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveGateAccessEnforcesLANOptInAndTLS(t *testing.T) {
	home := passwordHome(t)
	loopback, err := resolveGateAccess(gateAccessInput{Hostname: "127.0.0.1"})
	require.NoError(t, err)
	assert.False(t, loopback.TLS)
	assert.False(t, loopback.SecureCookie)

	_, err = resolveGateAccess(gateAccessInput{Hostname: "0.0.0.0"})
	require.ErrorContains(t, err, "ENNOTE_ALLOW_LAN=1")

	_, err = resolveGateAccess(gateAccessInput{HomeDir: home, Hostname: "0.0.0.0", AllowLAN: "1"})
	require.ErrorContains(t, err, "ENNOTE_ALLOW_INSECURE_LAN=1")

	insecure, err := resolveGateAccess(gateAccessInput{HomeDir: home, Hostname: "0.0.0.0", AllowLAN: "1", AllowInsecureLAN: "1"})
	require.NoError(t, err)
	assert.True(t, insecure.InsecureLAN)
	assert.False(t, insecure.SecureCookie)
	assert.Equal(t, "http", insecure.Scheme())

	tlsAccess, err := resolveGateAccess(gateAccessInput{
		HomeDir: home, Hostname: "0.0.0.0", AllowLAN: "1", TLSCert: "cert.pem", TLSKey: "key.pem",
	})
	require.NoError(t, err)
	assert.True(t, tlsAccess.TLS)
	assert.True(t, tlsAccess.SecureCookie)
	assert.False(t, tlsAccess.InsecureLAN)
	assert.Equal(t, "https", tlsAccess.Scheme())

	_, err = resolveGateAccess(gateAccessInput{HomeDir: home, Hostname: "0.0.0.0", AllowLAN: "1", TLSCert: "cert.pem"})
	require.ErrorContains(t, err, "ENNOTE_TLS_CERT and ENNOTE_TLS_KEY")
}

// passwordHome returns an ENNOTE_HOME whose local password is already set, which
// is the precondition for any non-loopback bind.
func passwordHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, "config"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(home, "config", "auth.json"), []byte(`{"hash":"x"}`), 0o600))
	return home
}

// TestResolveGateAccessRequiresPasswordBeforeLAN pins the precondition that lets
// the host guard relax later: an unclaimed install must never be reachable from
// the network, because /setup is the one endpoint DNS rebinding could still win.
func TestResolveGateAccessRequiresPasswordBeforeLAN(t *testing.T) {
	input := gateAccessInput{Hostname: "0.0.0.0", AllowLAN: "1", AllowInsecureLAN: "1"}

	input.HomeDir = ""
	require.ErrorContains(t, resolveGateAccessErr(input), "ennote passwd")

	input.HomeDir = t.TempDir() // no config/auth.json yet
	require.ErrorContains(t, resolveGateAccessErr(input), "ennote passwd")

	dirHome := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dirHome, "config", "auth.json"), 0o700))
	input.HomeDir = dirHome // a directory is not a password
	require.ErrorContains(t, resolveGateAccessErr(input), "ennote passwd")

	input.HomeDir = passwordHome(t)
	_, err := resolveGateAccess(input)
	require.NoError(t, err)

	// Loopback stays usable before setup: that is how the operator sets the password.
	_, err = resolveGateAccess(gateAccessInput{HomeDir: t.TempDir(), Hostname: "127.0.0.1"})
	require.NoError(t, err)
}

func resolveGateAccessErr(input gateAccessInput) error {
	_, err := resolveGateAccess(input)
	return err
}
