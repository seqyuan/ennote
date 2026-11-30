package keyring

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetFailsClosedWithoutSessionBus(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	_, err := SecretService{}.Get("ennote", "provider-1")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrUnavailable), "want ErrUnavailable, got %v", err)
}

func TestGetFailsClosedOnDeadBusAddress(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "absent-bus"))
	t.Setenv("XDG_RUNTIME_DIR", "")
	start := time.Now()
	_, err := SecretService{}.Get("ennote", "provider-1")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrUnavailable), "want ErrUnavailable, got %v", err)
	assert.Less(t, time.Since(start), 5*time.Second, "fail-closed must be bounded")
}

func TestGetFailsClosedOnUnresponsiveBus(t *testing.T) {
	// A socket that accepts but never speaks D-Bus: the timeout must bound the
	// call instead of hanging the credential resolution path.
	dir := t.TempDir()
	socket := filepath.Join(dir, "silent-bus")
	ln, err := net.Listen("unix", socket)
	require.NoError(t, err)
	defer ln.Close()

	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+socket)
	t.Setenv("XDG_RUNTIME_DIR", "")
	start := time.Now()
	_, err = SecretService{Timeout: 200 * time.Millisecond}.Get("ennote", "provider-1")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrUnavailable), "want ErrUnavailable, got %v", err)
	assert.Less(t, time.Since(start), 3*time.Second, "timeout must bound the call")
}

func TestGetRequiresServiceAndAccount(t *testing.T) {
	_, err := SecretService{}.Get("", "account")
	assert.True(t, errors.Is(err, ErrNotFound))
	_, err = SecretService{}.Get("service", "")
	assert.True(t, errors.Is(err, ErrNotFound))
}

// Live qualification against the host's real Secret Service. Gated because CI
// is headless; run on a desktop session with:
//
//	ENNOTE_LIVE_KEYRING=1 DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$UID/bus \
//	  go test ./internal/keyring/ -run TestLive -v
func TestLiveSecretServiceRoundTrip(t *testing.T) {
	if os.Getenv("ENNOTE_LIVE_KEYRING") != "1" {
		t.Skip("set ENNOTE_LIVE_KEYRING=1 with a session bus to run")
	}
	service, account := "ennote-m7b-test", "roundtrip"

	conn, err := dialSessionBus(context.Background())
	require.NoError(t, err, "session bus must be reachable for the live test")
	defer conn.Close()
	root := conn.Object(secretsBusName, secretsRootPath)

	var session dbus.ObjectPath
	var openOutput dbus.Variant
	require.NoError(t, root.Call(secretsServiceIface+".OpenSession", 0,
		"plain", dbus.MakeVariant("")).Store(&openOutput, &session))
	defer conn.Object(secretsBusName, session).Call("org.freedesktop.Secret.Session.Close", 0)

	// The login collection is typically locked on a headless session;
	// gnome-keyring's ephemeral "session" collection is unlocked and
	// memory-only. CreateItem lives on the Collection interface (test-only:
	// the shipped resolver is read-side, plan §1).
	collection := conn.Object(secretsBusName, "/org/freedesktop/secrets/collection/session")
	var item, prompt dbus.ObjectPath
	require.NoError(t, collection.Call("org.freedesktop.Secret.Collection.CreateItem", 0,
		map[string]dbus.Variant{
			"org.freedesktop.Secret.Item.Label":      dbus.MakeVariant("ennote M7b live test"),
			"org.freedesktop.Secret.Item.Attributes": dbus.MakeVariant(map[string]string{"service": service, "account": account}),
		},
		struct {
			Session     dbus.ObjectPath
			IV          []byte
			Value       []byte
			ContentType string
		}{Session: session, IV: []byte{}, Value: []byte("sk-live-m7b"), ContentType: "text/plain"},
		false).Store(&item, &prompt))
	require.Equal(t, dbus.ObjectPath("/"), prompt, "live test must not require an interactive prompt")
	defer conn.Object(secretsBusName, item).Call("org.freedesktop.Secret.Item.Delete", 0)

	got, err := SecretService{}.Get(service, account)
	require.NoError(t, err)
	assert.Equal(t, "sk-live-m7b", got)

	_, err = SecretService{}.Get(service, "absent-account")
	assert.True(t, errors.Is(err, ErrNotFound), "want ErrNotFound, got %v", err)
}
