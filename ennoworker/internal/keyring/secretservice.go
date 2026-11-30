// Package keyring resolves credential references against the Linux Secret
// Service (D-Bus org.freedesktop.secrets). It is read-only: entries are created
// by the user's keyring manager (e.g. `secret-tool store --label=… service <s>
// account <a>`), never by the Worker. Scope is Linux only by product decision
// (AGENTS.md Platform Scope); there are no GOOS branches — on a host without a
// session bus every call fails closed with ErrUnavailable.
package keyring

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

var (
	ErrUnavailable = errors.New("secret service unavailable")
	ErrLocked      = errors.New("keyring entry is locked")
	ErrNotFound    = errors.New("keyring entry not found")
)

const (
	secretsBusName      = "org.freedesktop.secrets"
	secretsServiceIface = "org.freedesktop.Secret.Service"
	secretsRootPath     = dbus.ObjectPath("/org/freedesktop/secrets")
	defaultTimeout      = 5 * time.Second
)

// SecretService implements llm.Keyring over the session bus. Connections are
// dialed per call and closed afterwards, so startup never touches the bus and
// a headless host only pays the cost when a keyring: reference is resolved.
type SecretService struct {
	Timeout time.Duration
}

func (s SecretService) Get(service, account string) (string, error) {
	if service == "" || account == "" {
		return "", fmt.Errorf("%w: service and account are required", ErrNotFound)
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	conn, err := dialSessionBus(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()

	root := conn.Object(secretsBusName, secretsRootPath)
	var session dbus.ObjectPath
	var openOutput dbus.Variant
	if err := root.CallWithContext(ctx, secretsServiceIface+".OpenSession", 0,
		"plain", dbus.MakeVariant("")).Store(&openOutput, &session); err != nil {
		return "", fmt.Errorf("%w: open session: %v", ErrUnavailable, err)
	}
	defer conn.Object(secretsBusName, session).CallWithContext(ctx,
		"org.freedesktop.Secret.Session.Close", 0)

	var unlocked, locked []dbus.ObjectPath
	if err := root.CallWithContext(ctx, secretsServiceIface+".SearchItems", 0,
		map[string]string{"service": service, "account": account}).Store(&unlocked, &locked); err != nil {
		return "", fmt.Errorf("%w: search items: %v", ErrUnavailable, err)
	}
	if len(unlocked) == 0 {
		if len(locked) > 0 {
			return "", fmt.Errorf("%w: %s/%s", ErrLocked, service, account)
		}
		return "", fmt.Errorf("%w: %s/%s", ErrNotFound, service, account)
	}

	// The Secret struct is (oayays): session, IV (empty for the plain
	// session), value, content type. Decode positionally so a struct layout
	// change surfaces as a clear error instead of a silent wrong field.
	var secret []interface{}
	item := conn.Object(secretsBusName, unlocked[0])
	if err := item.CallWithContext(ctx, "org.freedesktop.Secret.Item.GetSecret", 0,
		session).Store(&secret); err != nil {
		return "", fmt.Errorf("%w: get secret: %v", ErrUnavailable, err)
	}
	if len(secret) < 3 {
		return "", fmt.Errorf("%w: malformed secret struct", ErrUnavailable)
	}
	valueBytes, ok := secret[2].([]byte)
	if !ok {
		return "", fmt.Errorf("%w: malformed secret value", ErrUnavailable)
	}
	value := strings.TrimSpace(string(valueBytes))
	if value == "" {
		return "", fmt.Errorf("%w: %s/%s is empty", ErrNotFound, service, account)
	}
	return value, nil
}

func dialSessionBus(ctx context.Context) (*dbus.Conn, error) {
	address := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	if address == "" {
		runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
		if runtimeDir == "" {
			return nil, fmt.Errorf("%w: no session bus (DBUS_SESSION_BUS_ADDRESS and XDG_RUNTIME_DIR are unset)", ErrUnavailable)
		}
		address = "unix:path=" + filepath.Join(runtimeDir, "bus")
	}
	conn, err := dbus.Dial(address, dbus.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("%w: dial session bus: %v", ErrUnavailable, err)
	}
	if err := conn.Auth(nil); err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: bus auth: %v", ErrUnavailable, err)
	}
	if err := conn.Hello(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: bus hello: %v", ErrUnavailable, err)
	}
	return conn, nil
}
