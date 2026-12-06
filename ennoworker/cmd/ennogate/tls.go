package main

// Self-signed LAN certificate for `ennote start --lan`.
//
// The gate owns TLS, so it also owns the fallback certificate: generating it here
// (crypto/x509) keeps the CLI free of an openssl dependency and keeps the private
// key inside ~/.ennote with mode 0600. An explicitly configured
// ENNOTE_TLS_CERT/ENNOTE_TLS_KEY pair always wins — this path only runs when the
// operator asked for LAN access without supplying one.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

const (
	lanCertValidity = 825 * 24 * time.Hour
	// Renew before expiry so a long-running install never serves a dead cert.
	lanCertRenewWindow = 30 * 24 * time.Hour
)

func lanCertPaths(home string) (certPath, keyPath string) {
	dir := filepath.Join(home, "tls")
	return filepath.Join(dir, "ennote.crt"), filepath.Join(dir, "ennote.key")
}

// ensureSelfSignedCert returns a usable certificate/key pair under home/tls,
// generating one when absent, unreadable, near expiry, or missing an address this
// host now has (a DHCP change must not leave the browser with a name mismatch).
func ensureSelfSignedCert(home string) (string, string, error) {
	certPath, keyPath := lanCertPaths(home)
	if reusable, err := lanCertReusable(certPath, keyPath); err == nil && reusable {
		return certPath, keyPath, nil
	}
	hosts, ips := lanCertNames()
	template := &x509.Certificate{
		SerialNumber:          newSerial(),
		Subject:               pkix.Name{CommonName: "ennote-lan", Organization: []string{"Ennote Local"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(lanCertValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              hosts,
		IPAddresses:           ips,
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("generate key: %w", err)
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return "", "", fmt.Errorf("create certificate: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", "", fmt.Errorf("encode key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(certPath), 0o700); err != nil {
		return "", "", fmt.Errorf("create tls directory: %w", err)
	}
	if err := writePEM(keyPath, "EC PRIVATE KEY", keyDER, 0o600); err != nil {
		return "", "", err
	}
	if err := writePEM(certPath, "CERTIFICATE", der, 0o644); err != nil {
		return "", "", err
	}
	slog.Info("generated self-signed LAN certificate; browsers will warn until it is trusted",
		"cert", certPath, "notAfter", template.NotAfter.Format(time.RFC3339))
	return certPath, keyPath, nil
}

// lanCertNames collects the names a LAN browser may legitimately use: loopback,
// this host's own name (and its mDNS spelling), and every address it currently
// holds. IP literals are always accepted by the host guard, so covering them here
// is what keeps the certificate warning limited to "untrusted issuer".
func lanCertNames() ([]string, []net.IP) {
	hosts := []string{"localhost"}
	ips := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	if name, err := os.Hostname(); err == nil && name != "" {
		hosts = append(hosts, name, name+".local")
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return hosts, ips
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP.IsLoopback() {
				continue
			}
			ips = append(ips, ipNet.IP)
		}
	}
	return hosts, ips
}

func lanCertReusable(certPath, keyPath string) (bool, error) {
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(keyPath); err != nil {
		return false, err
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return false, fmt.Errorf("certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return false, err
	}
	if time.Now().Add(lanCertRenewWindow).After(cert.NotAfter) {
		return false, fmt.Errorf("certificate expires soon")
	}
	_, ips := lanCertNames()
	for _, ip := range ips {
		if !ip.Equal(net.ParseIP("127.0.0.1")) && !ip.Equal(net.ParseIP("::1")) && cert.VerifyHostname(ip.String()) != nil {
			return false, fmt.Errorf("certificate does not cover %s", ip)
		}
	}
	return true, nil
}

func newSerial() *big.Int {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, limit)
	if err != nil {
		// A certificate serial must be unique, not secret; failing closed here
		// would refuse LAN startup over a CSPRNG hiccup.
		return big.NewInt(time.Now().UnixNano())
	}
	return serial
}

// writePEM writes through a temporary file so a crash cannot leave a half-written
// key that the next start would treat as reusable.
func writePEM(path, blockType string, der []byte, mode os.FileMode) error {
	encoded := pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, encoded, mode); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("install %s: %w", filepath.Base(path), err)
	}
	return nil
}
