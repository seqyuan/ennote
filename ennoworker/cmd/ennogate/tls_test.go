package main

import (
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnsureSelfSignedCertGeneratesUsablePair(t *testing.T) {
	home := t.TempDir()
	certPath, keyPath, err := ensureSelfSignedCert(home)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, "tls", "ennote.crt"), certPath)
	assert.Equal(t, filepath.Join(home, "tls", "ennote.key"), keyPath)

	keyInfo, err := os.Stat(keyPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), keyInfo.Mode().Perm(), "the private key must not be group/world readable")

	certPEM, err := os.ReadFile(certPath)
	require.NoError(t, err)
	block, _ := pem.Decode(certPEM)
	require.NotNil(t, block)
	cert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	assert.NoError(t, cert.VerifyHostname("127.0.0.1"))
	assert.NoError(t, cert.VerifyHostname("localhost"))
	assert.Contains(t, cert.DNSNames, "localhost")
	assert.True(t, cert.NotAfter.After(cert.NotBefore))

	// A second start reuses the pair instead of rotating it under logged-in browsers.
	firstCert, err := os.ReadFile(certPath)
	require.NoError(t, err)
	firstKey, err := os.ReadFile(keyPath)
	require.NoError(t, err)
	_, _, err = ensureSelfSignedCert(home)
	require.NoError(t, err)
	againCert, err := os.ReadFile(certPath)
	require.NoError(t, err)
	againKey, err := os.ReadFile(keyPath)
	require.NoError(t, err)
	assert.Equal(t, firstCert, againCert)
	assert.Equal(t, firstKey, againKey)
}

func TestEnsureSelfSignedCertRegeneratesWhenUnusable(t *testing.T) {
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, "tls"), 0o700))
	certPath, keyPath := lanCertPaths(home)
	require.NoError(t, os.WriteFile(certPath, []byte("not a certificate"), 0o644))
	require.NoError(t, os.WriteFile(keyPath, []byte("not a key"), 0o600))

	_, _, err := ensureSelfSignedCert(home)
	require.NoError(t, err)
	certPEM, err := os.ReadFile(certPath)
	require.NoError(t, err)
	block, _ := pem.Decode(certPEM)
	require.NotNil(t, block, "a corrupt certificate must be replaced, not served")
	_, err = x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
}

func TestEnsureSelfSignedCertRequiresAKeyFile(t *testing.T) {
	home := t.TempDir()
	_, _, err := ensureSelfSignedCert(home)
	require.NoError(t, err)
	_, keyPath := lanCertPaths(home)
	require.NoError(t, os.Remove(keyPath))

	_, _, err = ensureSelfSignedCert(home)
	require.NoError(t, err)
	assert.FileExists(t, keyPath)
}
