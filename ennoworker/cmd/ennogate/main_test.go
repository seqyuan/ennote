package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/runtimeinfo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// ReadTimeout bounds the whole request body: a non-zero cap truncates slow
// multipart uploads mid-stream. Header arrival must stay bounded instead.
func TestGateHTTPServerDoesNotCapRequestBodyTime(t *testing.T) {
	server := newGateHTTPServer(http.NotFoundHandler())
	assert.Zero(t, server.ReadTimeout, "a body read deadline cuts slow uploads")
	assert.Zero(t, server.WriteTimeout, "a write deadline cuts SSE streams")
	assert.Positive(t, server.ReadHeaderTimeout, "header arrival must stay bounded")
}

func TestValidateLoopbackWorkerURL(t *testing.T) {
	for _, valid := range []string{"http://127.0.0.1:30145", "http://[::1]:30145"} {
		require.NoError(t, validateLoopbackWorkerURL(valid), valid)
	}
	for _, invalid := range []string{
		"https://127.0.0.1:30145", "http://localhost:30145", "http://192.0.2.10:30145",
		"http://127.0.0.1", "http://user@127.0.0.1:30145", "http://127.0.0.1:30145/path",
	} {
		assert.Error(t, validateLoopbackWorkerURL(invalid), invalid)
	}
}

func TestSetSessionCookieSecureFollowsTLS(t *testing.T) {
	for _, secure := range []bool{true, false} {
		gate := &Gate{Port: "45131", SecureCookie: secure}
		recorder := httptest.NewRecorder()
		gate.setSessionCookie(recorder, "token", 60)
		cookies := recorder.Result().Cookies()
		require.Len(t, cookies, 1)
		assert.Equal(t, secure, cookies[0].Secure)
		assert.True(t, cookies[0].HttpOnly)
	}
}

func TestProbeWorkerRequiresReadyAuthenticatedMatchingInstance(t *testing.T) {
	const token = "private-bootstrap-token"
	const instanceID = "worker-instance"
	readyStatus := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/health/ready":
			w.WriteHeader(readyStatus)
			fmt.Fprint(w, `{"data":{"status":"ready"}}`)
		case "/v1/runtime":
			if r.Header.Get("Authorization") != "Bearer "+token {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			fmt.Fprintf(w, `{"data":{"instanceId":%q}}`, instanceID)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	state := &runtimeinfo.WorkerState{
		Version: runtimeinfo.StateVersion, URL: server.URL, PID: os.Getpid(),
		InstanceID: instanceID, BootstrapToken: token, StartedAt: time.Now(),
	}
	require.NoError(t, probeWorker(context.Background(), state))

	wrongToken := *state
	wrongToken.BootstrapToken = "wrong-secret"
	err := probeWorker(context.Background(), &wrongToken)
	assert.ErrorContains(t, err, "HTTP 401")
	assert.NotContains(t, err.Error(), wrongToken.BootstrapToken)

	wrongInstance := *state
	wrongInstance.InstanceID = "other-instance"
	assert.ErrorContains(t, probeWorker(context.Background(), &wrongInstance), "does not match")

	readyStatus = http.StatusServiceUnavailable
	assert.ErrorContains(t, probeWorker(context.Background(), state), "HTTP 503")
}

func TestWorkerStatePathUsesRuntimeDirectory(t *testing.T) {
	home := t.TempDir()
	assert.Equal(t, filepath.Join(home, "runtime", "worker-state.json"), workerStatePath(home))
}

func TestProcessAliveRecognizesCurrentAndMissingProcess(t *testing.T) {
	assert.True(t, processAlive(os.Getpid()))
	assert.False(t, processAlive(-1))
}

// gateRequest builds a request the way a browser on the gate's own port sends
// it: Host and Origin are the loopback address. Tests that exercise the host
// guard override req.Host (and usually Origin) afterwards.
func gateRequest(method, target, body, origin, remote string) *http.Request {
	var bodyReader io.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:45131"+target, bodyReader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.RemoteAddr = remote
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	return req
}

func TestGateRequiresSetupAndLoginBeforeStaticOrWorkerAccess(t *testing.T) {
	home := t.TempDir()
	staticDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, "config"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("STATIC_APP"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(staticDir, "graphs.html"), []byte("GRAPHS_APP"), 0o600))
	var upstreamCalls atomic.Int32
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		assert.Equal(t, "Bearer worker-token", r.Header.Get("Authorization"))
		assert.Equal(t, "/v1/health/ready", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":{"status":"ready"}}`)
	}))
	defer worker.Close()
	gate := &Gate{HomeDir: home, StaticDir: staticDir, WorkerURL: worker.URL, Token: "worker-token"}
	handler := gate.handler()

	root := httptest.NewRecorder()
	handler.ServeHTTP(root, gateRequest(http.MethodGet, "/", "", "", "127.0.0.1:9"))
	assert.Equal(t, http.StatusSeeOther, root.Code)
	assert.Equal(t, "/setup", root.Header().Get("Location"))

	setupPage := httptest.NewRecorder()
	handler.ServeHTTP(setupPage, gateRequest(http.MethodGet, "/setup", "", "", "127.0.0.1:9"))
	assert.Equal(t, http.StatusOK, setupPage.Code)
	assert.Contains(t, setupPage.Body.String(), "Set Password")

	blockedProxy := httptest.NewRecorder()
	handler.ServeHTTP(blockedProxy, gateRequest(http.MethodGet, "/api/worker/v1/health/ready", "", "", "127.0.0.1:9"))
	assert.Equal(t, http.StatusPreconditionRequired, blockedProxy.Code)
	assert.Zero(t, upstreamCalls.Load())

	foreignSetup := gateRequest(http.MethodPost, "/api/auth/setup", `{"password":"test-password"}`, "https://attacker.example", "127.0.0.1:9")
	foreignResponse := httptest.NewRecorder()
	handler.ServeHTTP(foreignResponse, foreignSetup)
	assert.Equal(t, http.StatusForbidden, foreignResponse.Code)

	lanSetup := gateRequest(http.MethodPost, "/api/auth/setup", `{"password":"test-password"}`, "http://192.0.2.10:45131", "192.0.2.10:9")
	lanSetup.Host = "192.0.2.10:45131"
	lanResponse := httptest.NewRecorder()
	handler.ServeHTTP(lanResponse, lanSetup)
	assert.Equal(t, http.StatusForbidden, lanResponse.Code)

	shortSetup := gateRequest(http.MethodPost, "/api/auth/setup", `{"password":"abcd"}`, "http://127.0.0.1:45131", "127.0.0.1:9")
	shortResponse := httptest.NewRecorder()
	handler.ServeHTTP(shortResponse, shortSetup)
	assert.Equal(t, http.StatusBadRequest, shortResponse.Code)

	setupRequest := gateRequest(http.MethodPost, "/api/auth/setup", `{"password":"test-password"}`, "http://127.0.0.1:45131", "127.0.0.1:9")
	setupResponse := httptest.NewRecorder()
	handler.ServeHTTP(setupResponse, setupRequest)
	require.Equal(t, http.StatusOK, setupResponse.Code, setupResponse.Body.String())
	authInfo, err := os.Stat(filepath.Join(home, "config", "auth.json"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), authInfo.Mode().Perm())

	loginRedirect := httptest.NewRecorder()
	handler.ServeHTTP(loginRedirect, gateRequest(http.MethodGet, "/", "", "", "127.0.0.1:9"))
	assert.Equal(t, "/login", loginRedirect.Header().Get("Location"))

	loginRequest := gateRequest(http.MethodPost, "/api/auth/login", `{"password":"test-password"}`, "http://127.0.0.1:45131", "127.0.0.1:9")
	loginResponse := httptest.NewRecorder()
	handler.ServeHTTP(loginResponse, loginRequest)
	require.Equal(t, http.StatusOK, loginResponse.Code, loginResponse.Body.String())
	result := loginResponse.Result()
	cookies := result.Cookies()
	require.Len(t, cookies, 1)
	sessionCookie := cookies[0]
	assert.True(t, sessionCookie.HttpOnly)
	assert.False(t, sessionCookie.Secure)
	assert.Equal(t, http.SameSiteLaxMode, sessionCookie.SameSite)

	staticRequest := gateRequest(http.MethodGet, "/", "", "", "127.0.0.1:9")
	staticRequest.AddCookie(sessionCookie)
	staticResponse := httptest.NewRecorder()
	handler.ServeHTTP(staticResponse, staticRequest)
	require.Equal(t, http.StatusOK, staticResponse.Code)
	assert.Equal(t, "STATIC_APP", staticResponse.Body.String())

	graphsRequest := gateRequest(http.MethodGet, "/graphs", "", "", "127.0.0.1:9")
	graphsRequest.AddCookie(sessionCookie)
	graphsResponse := httptest.NewRecorder()
	handler.ServeHTTP(graphsResponse, graphsRequest)
	require.Equal(t, http.StatusOK, graphsResponse.Code)
	assert.Equal(t, "GRAPHS_APP", graphsResponse.Body.String())

	proxyRequest := gateRequest(http.MethodGet, "/api/worker/v1/health/ready", "", "", "127.0.0.1:9")
	proxyRequest.AddCookie(sessionCookie)
	proxyResponse := httptest.NewRecorder()
	handler.ServeHTTP(proxyResponse, proxyRequest)
	require.Equal(t, http.StatusOK, proxyResponse.Code, proxyResponse.Body.String())
	assert.Equal(t, int32(1), upstreamCalls.Load())

	logoutRequest := gateRequest(http.MethodPost, "/api/auth/logout", "", "http://127.0.0.1:45131", "127.0.0.1:9")
	logoutRequest.AddCookie(sessionCookie)
	logoutResponse := httptest.NewRecorder()
	handler.ServeHTTP(logoutResponse, logoutRequest)
	require.Equal(t, http.StatusOK, logoutResponse.Code)

	afterLogout := gateRequest(http.MethodGet, "/", "", "", "127.0.0.1:9")
	afterLogout.AddCookie(sessionCookie)
	afterLogoutResponse := httptest.NewRecorder()
	handler.ServeHTTP(afterLogoutResponse, afterLogout)
	assert.Equal(t, http.StatusSeeOther, afterLogoutResponse.Code)
	assert.Equal(t, "/login", afterLogoutResponse.Header().Get("Location"))
}

// The Stat check in setupPassword is a fast path, not the guard: concurrent
// setups can all pass it before any of them writes. O_EXCL must make the
// create itself single-shot — exactly one winner, every loser a 409, and the
// stored hash belongs to the winner.
func TestGateSetupPasswordIsSingleShotUnderConcurrency(t *testing.T) {
	home := t.TempDir()
	staticDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("STATIC"), 0o600))
	gate := &Gate{HomeDir: home, StaticDir: staticDir, WorkerURL: "http://127.0.0.1:9", Token: "token"}
	handler := gate.handler()

	const racers = 8
	codes := make([]int, racers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			request := gateRequest(http.MethodPost, "/api/auth/setup",
				fmt.Sprintf(`{"password":"racer-password-%d"}`, i),
				"http://127.0.0.1:45131", "127.0.0.1:9")
			recorder := httptest.NewRecorder()
			<-start
			handler.ServeHTTP(recorder, request)
			codes[i] = recorder.Code
		}(i)
	}
	close(start)
	wg.Wait()

	winner := -1
	for i, code := range codes {
		switch code {
		case http.StatusOK:
			require.Equal(t, -1, winner, "more than one setup request won the race")
			winner = i
		case http.StatusConflict:
		default:
			t.Fatalf("racer %d: unexpected setup status %d", i, code)
		}
	}
	require.NotEqual(t, -1, winner, "no setup request succeeded")

	contents, err := os.ReadFile(filepath.Join(home, "config", "auth.json"))
	require.NoError(t, err)
	var stored struct{ Hash string }
	require.NoError(t, json.Unmarshal(contents, &stored))
	require.NoError(t, bcrypt.CompareHashAndPassword([]byte(stored.Hash), []byte(fmt.Sprintf("racer-password-%d", winner))))

	late := httptest.NewRecorder()
	handler.ServeHTTP(late, gateRequest(http.MethodPost, "/api/auth/setup", `{"password":"late-password"}`, "http://127.0.0.1:45131", "127.0.0.1:9"))
	assert.Equal(t, http.StatusConflict, late.Code)
}

func TestGateRejectsSetupPageFromNonLoopback(t *testing.T) {
	home := t.TempDir()
	staticDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, "config"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("STATIC"), 0o600))
	gate := &Gate{HomeDir: home, StaticDir: staticDir, WorkerURL: "http://127.0.0.1:9", Token: "token"}
	handler := gate.handler()

	lanPage := httptest.NewRecorder()
	handler.ServeHTTP(lanPage, gateRequest(http.MethodGet, "/setup", "", "", "192.0.2.10:9"))
	assert.Equal(t, http.StatusForbidden, lanPage.Code)
	assert.Contains(t, lanPage.Body.String(), "localhost")
}

func TestGateLocksLoginAfterRepeatedFailures(t *testing.T) {
	home := t.TempDir()
	staticDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, "config"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("STATIC"), 0o600))
	gate := &Gate{HomeDir: home, StaticDir: staticDir, WorkerURL: "http://127.0.0.1:9", Token: "token", LoginMaxFailures: 3, LoginLockout: time.Hour}
	handler := gate.handler()

	setup := gateRequest(http.MethodPost, "/api/auth/setup", `{"password":"test-password"}`, "http://127.0.0.1:45131", "127.0.0.1:9")
	setupResponse := httptest.NewRecorder()
	handler.ServeHTTP(setupResponse, setup)
	require.Equal(t, http.StatusOK, setupResponse.Code, setupResponse.Body.String())

	for i := 0; i < 3; i++ {
		wrong := gateRequest(http.MethodPost, "/api/auth/login", `{"password":"nope-nope"}`, "http://127.0.0.1:45131", "192.0.2.20:9")
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, wrong)
		assert.Equal(t, http.StatusUnauthorized, resp.Code)
	}
	locked := gateRequest(http.MethodPost, "/api/auth/login", `{"password":"test-password"}`, "http://127.0.0.1:45131", "192.0.2.20:9")
	lockedResponse := httptest.NewRecorder()
	handler.ServeHTTP(lockedResponse, locked)
	assert.Equal(t, http.StatusTooManyRequests, lockedResponse.Code)
	assert.NotEmpty(t, lockedResponse.Header().Get("Retry-After"))
}

func TestLoginLimiterEvictsExpiredRecords(t *testing.T) {
	lockout := 15 * time.Minute
	base := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	limiter := &loginLimiter{}

	// One IP locks out and re-offends after the lockout expires (renewing it);
	// another fails once inside the window; a third failed long ago with no lock.
	limiter.fail("192.0.2.1", base, lockout, 1)
	limiter.fail("192.0.2.1", base.Add(20*time.Minute), lockout, 1)
	limiter.fail("192.0.2.2", base.Add(lockout), lockout, 5)
	limiter.fail("192.0.2.3", base, lockout, 5)

	// A new failure after 2×lockout sweeps the stale record but keeps the
	// still-locked one and the recent one.
	limiter.fail("192.0.2.4", base.Add(2*lockout+time.Minute), lockout, 5)
	limiter.mu.Lock()
	_, staleGone := limiter.failed["192.0.2.3"]
	_, lockedKept := limiter.failed["192.0.2.1"]
	_, recentKept := limiter.failed["192.0.2.2"]
	limiter.mu.Unlock()
	assert.False(t, staleGone, "expired record must be evicted")
	assert.True(t, lockedKept, "a record still inside its lockout must survive")
	assert.True(t, recentKept, "a record inside the failure window must survive")

	// The locked IP is still blocked; the evicted IP starts fresh.
	_, blocked := limiter.blocked("192.0.2.1", base.Add(2*lockout+time.Minute))
	assert.True(t, blocked)
	_, evictedBlocked := limiter.blocked("192.0.2.3", base.Add(2*lockout+time.Minute))
	assert.False(t, evictedBlocked)
}

func TestNormalizeHost(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:45131":  "127.0.0.1",
		"127.0.0.1":        "127.0.0.1",
		"LOCALHOST:45131":  "localhost",
		"localhost.":       "localhost",
		"localhost.:45131": "localhost",
		"[::1]:45131":      "::1",
		"[::1]":            "::1",
		"::1":              "::1",
		"evil.example:80":  "evil.example",
		"":                 "",
	}
	for input, want := range cases {
		assert.Equal(t, want, normalizeHost(input), input)
	}
}

func TestParseGateAllowedHostsNormalizesEntries(t *testing.T) {
	assert.Empty(t, parseGateAllowedHosts(""))
	assert.Empty(t, parseGateAllowedHosts(" , ,"))
	assert.Equal(t, []string{"ennote.example", "myhost.local"},
		parseGateAllowedHosts(" Ennote.Example:443 , myhost.local. ,"))
}

// TestGateHostAllowlist covers the DNS-rebinding hole: a rebound DNS name reaches
// the gate over 127.0.0.1 with Host == Origin == the attacker's domain, so CSRF
// and the loopback check would both pass. The host guard has to reject it first.
func TestGateHostAllowlist(t *testing.T) {
	const setupBody = `{"password":"test-password"}`
	cases := []struct {
		name          string
		bindHost      string
		allowedHosts  string
		method        string
		target        string
		host          string
		origin        string
		remote        string
		wantStatus    int
		wantBodyParts []string
	}{
		{
			name: "wildcard bind rejects rebound dns name", bindHost: "0.0.0.0",
			method: http.MethodPost, target: "/api/auth/setup", host: "evil.example",
			origin: "http://evil.example", remote: "127.0.0.1:9", wantStatus: http.StatusForbidden,
			wantBodyParts: []string{"host_not_allowed", "ENNOTE_GATE_ALLOWED_HOSTS"},
		},
		{
			name: "wildcard bind allows lan ip literal", bindHost: "0.0.0.0",
			method: http.MethodPost, target: "/api/auth/setup", host: "192.168.1.5:4123",
			origin: "http://192.168.1.5:4123", remote: "127.0.0.1:9", wantStatus: http.StatusOK,
		},
		{
			name: "wildcard bind rejects unlisted mdns name", bindHost: "0.0.0.0",
			method: http.MethodPost, target: "/api/auth/setup", host: "myhost.local:4123",
			origin: "http://myhost.local:4123", remote: "127.0.0.1:9", wantStatus: http.StatusForbidden,
			wantBodyParts: []string{"host_not_allowed"},
		},
		{
			name: "ipv6 wildcard bind behaves like ipv4 wildcard", bindHost: "::",
			method: http.MethodPost, target: "/api/auth/setup", host: "evil.example",
			origin: "http://evil.example", remote: "127.0.0.1:9", wantStatus: http.StatusForbidden,
		},
		{
			name: "allowlist admits configured dns name", bindHost: "0.0.0.0", allowedHosts: "myhost.local",
			method: http.MethodPost, target: "/api/auth/setup", host: "myhost.local:4123",
			origin: "http://myhost.local:4123", remote: "127.0.0.1:9", wantStatus: http.StatusOK,
		},
		{
			name: "allowlist entry is normalized before matching", bindHost: "0.0.0.0", allowedHosts: " MyHost.Local:443 ,",
			method: http.MethodPost, target: "/api/auth/setup", host: "myhost.local:4123",
			origin: "http://myhost.local:4123", remote: "127.0.0.1:9", wantStatus: http.StatusOK,
		},
		{
			name: "allowlist matches host without port", bindHost: "0.0.0.0", allowedHosts: "myhost.local",
			method: http.MethodPost, target: "/api/auth/setup", host: "myhost.local",
			origin: "http://myhost.local", remote: "127.0.0.1:9", wantStatus: http.StatusOK,
		},
		{
			name: "loopback bind allows localhost", bindHost: "127.0.0.1",
			method: http.MethodPost, target: "/api/auth/setup", host: "localhost:4123",
			origin: "http://localhost:4123", remote: "127.0.0.1:9", wantStatus: http.StatusOK,
		},
		{
			name: "loopback bind allows ipv4 loopback", bindHost: "127.0.0.1",
			method: http.MethodPost, target: "/api/auth/setup", host: "127.0.0.1:4123",
			origin: "http://127.0.0.1:4123", remote: "127.0.0.1:9", wantStatus: http.StatusOK,
		},
		{
			name: "loopback bind allows ipv6 loopback", bindHost: "127.0.0.1",
			method: http.MethodPost, target: "/api/auth/setup", host: "[::1]:4123",
			origin: "http://[::1]:4123", remote: "127.0.0.1:9", wantStatus: http.StatusOK,
		},
		{
			name: "trailing dot and uppercase are normalized", bindHost: "127.0.0.1",
			method: http.MethodPost, target: "/api/auth/setup", host: "LOCALHOST.:4123",
			origin: "http://LOCALHOST.:4123", remote: "127.0.0.1:9", wantStatus: http.StatusOK,
		},
		{
			name: "loopback bind rejects unlisted dns name", bindHost: "127.0.0.1",
			method: http.MethodPost, target: "/api/auth/setup", host: "evil.example",
			origin: "http://evil.example", remote: "127.0.0.1:9", wantStatus: http.StatusForbidden,
		},
		{
			name: "trailing dot does not bypass the allowlist", bindHost: "0.0.0.0",
			method: http.MethodPost, target: "/api/auth/setup", host: "evil.example.",
			origin: "http://evil.example.", remote: "127.0.0.1:9", wantStatus: http.StatusForbidden,
		},
		{
			name: "empty host is rejected", bindHost: "0.0.0.0",
			method: http.MethodPost, target: "/api/auth/setup", host: "",
			origin: "http://evil.example", remote: "127.0.0.1:9", wantStatus: http.StatusForbidden,
		},
		{
			name: "read request from rebound dns name is rejected", bindHost: "0.0.0.0",
			method: http.MethodGet, target: "/", host: "evil.example",
			remote: "127.0.0.1:9", wantStatus: http.StatusForbidden,
			wantBodyParts: []string{"host_not_allowed"},
		},
		{
			name: "host guard runs before authentication", bindHost: "0.0.0.0",
			method: http.MethodGet, target: "/api/worker/v1/health/ready", host: "evil.example",
			remote: "127.0.0.1:9", wantStatus: http.StatusForbidden,
			wantBodyParts: []string{"host_not_allowed"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			staticDir := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(home, "config"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("STATIC"), 0o600))
			gate := &Gate{
				HomeDir: home, Port: "45131", StaticDir: staticDir,
				WorkerURL: "http://127.0.0.1:9", Token: "token",
				BindHost: tc.bindHost, AllowedHosts: parseGateAllowedHosts(tc.allowedHosts),
			}
			handler := gate.handler()

			body := ""
			if tc.method == http.MethodPost {
				body = setupBody
			}
			request := gateRequest(tc.method, tc.target, body, tc.origin, tc.remote)
			request.Host = tc.host

			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			require.Equal(t, tc.wantStatus, response.Code, response.Body.String())
			for _, part := range tc.wantBodyParts {
				assert.Contains(t, response.Body.String(), part)
			}
			authFile := filepath.Join(home, "config", "auth.json")
			if tc.wantStatus == http.StatusOK {
				assert.FileExists(t, authFile)
				return
			}
			assert.NoFileExists(t, authFile)
		})
	}
}

// TestGateHostGuardAfterPasswordSetup pins the other half of the policy: once a
// password exists, hostname access needs no ENNOTE_GATE_ALLOWED_HOSTS entry, and
// a rebound name still cannot claim or read anything — /setup is single-shot and
// loopback-only, and every business route still demands a session cookie.
func TestGateHostGuardAfterPasswordSetup(t *testing.T) {
	cases := []struct {
		name       string
		method     string
		target     string
		host       string
		origin     string
		body       string
		authFile   string
		wantStatus int
		wantBody   string
	}{
		{
			name: "hostname reaches the login redirect without an allowlist", method: http.MethodGet,
			target: "/", host: "myhost.local:45131", authFile: `{"hash":"x"}`,
			wantStatus: http.StatusSeeOther,
		},
		{
			name: "rebound name gets 401, not the host guard", method: http.MethodGet,
			target: "/api/worker/v1/health/ready", host: "evil.example", authFile: `{"hash":"x"}`,
			wantStatus: http.StatusUnauthorized, wantBody: "unauthorized",
		},
		{
			name: "rebound name cannot reset an existing password", method: http.MethodPost,
			target: "/api/auth/setup", host: "evil.example", origin: "http://evil.example",
			body: `{"password":"attacker-password"}`, authFile: `{"hash":"x"}`,
			wantStatus: http.StatusConflict, wantBody: "password already set",
		},
		{
			name: "unreadable auth state fails closed", method: http.MethodGet,
			target: "/api/worker/v1/health/ready", host: "evil.example", authFile: `not json`,
			wantStatus: http.StatusForbidden, wantBody: "host_not_allowed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			staticDir := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(home, "config"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(home, "config", "auth.json"), []byte(tc.authFile), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("STATIC"), 0o600))
			gate := &Gate{
				HomeDir: home, Port: "45131", StaticDir: staticDir,
				WorkerURL: "http://127.0.0.1:9", Token: "token", BindHost: "0.0.0.0",
			}
			request := gateRequest(tc.method, tc.target, tc.body, tc.origin, "127.0.0.1:9")
			request.Host = tc.host
			response := httptest.NewRecorder()
			gate.handler().ServeHTTP(response, request)
			require.Equal(t, tc.wantStatus, response.Code, response.Body.String())
			if tc.wantBody != "" {
				assert.Contains(t, response.Body.String(), tc.wantBody)
			}
		})
	}
}

// TestProxyFailureCarriesNoWorkerIdentity pins the other half of the client's
// offline contract. X-Ennote-Worker-Instance is the only evidence that the Worker
// process itself answered, so a page the gate writes on its own must not carry
// it: if some future middleware stamped the header on every gate response, the
// App could never tell a missing Worker from a degraded one and would sit
// writable against a process that is gone.
func TestProxyFailureCarriesNoWorkerIdentity(t *testing.T) {
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, "config"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(home, "config", "auth.json"), []byte(`{"hash":"x"}`), 0o600))

	// A port nothing listens on: the reverse proxy cannot reach the Worker and
	// writes its own 502.
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	gate := &Gate{HomeDir: home, StaticDir: t.TempDir(), Port: "45131", WorkerURL: deadURL, Token: "worker-token"}
	handler := gate.handler()

	token := strings.Repeat("ab", 32) // the shape generateToken produces
	passwordHash, configured, err := gate.authHash()
	require.NoError(t, err)
	require.True(t, configured)
	sessions := gate.boundSessions(passwordHash)
	require.NoError(t, sessions.issue(token))

	request := gateRequest(http.MethodGet, "/api/worker/v1/health/live", "", "", "127.0.0.1:9")
	request.AddCookie(&http.Cookie{Name: gate.cookieName(), Value: token})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	require.Equal(t, http.StatusBadGateway, response.Code, response.Body.String())
	assert.Empty(t, response.Header().Get("X-Ennote-Worker-Instance"))
}

// TestProxyWorkerPreservesEscapedSlashInPath pins the model-id routing fix: a
// model id is "provider/model", so the browser sends it %2F-encoded. The gate
// strips its /api/worker prefix from the decoded path; if it does not also strip
// the raw (escaped) path, the %2F is lost and the Worker sees a literal
// two-segment path that its single-segment {modelID} wildcard cannot match.
func TestProxyWorkerPreservesEscapedSlashInPath(t *testing.T) {
	home := t.TempDir()
	staticDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, "config"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("STATIC"), 0o600))
	var gotEscaped, gotPath string
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotEscaped = r.URL.EscapedPath()
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":{}}`)
	}))
	defer worker.Close()
	gate := &Gate{HomeDir: home, StaticDir: staticDir, WorkerURL: worker.URL, Token: "worker-token", Port: "45131"}
	handler := gate.handler()

	setup := gateRequest(http.MethodPost, "/api/auth/setup", `{"password":"test-password"}`, "http://127.0.0.1:45131", "127.0.0.1:9")
	setupResp := httptest.NewRecorder()
	handler.ServeHTTP(setupResp, setup)
	require.Equal(t, http.StatusOK, setupResp.Code, setupResp.Body.String())
	login := gateRequest(http.MethodPost, "/api/auth/login", `{"password":"test-password"}`, "http://127.0.0.1:45131", "127.0.0.1:9")
	loginResp := httptest.NewRecorder()
	handler.ServeHTTP(loginResp, login)
	require.Equal(t, http.StatusOK, loginResp.Code, loginResp.Body.String())
	cookies := loginResp.Result().Cookies()
	require.Len(t, cookies, 1)

	req := gateRequest(http.MethodPut, "/api/worker/v1/model-profiles/deepseek%2Fdeepseek-chat", `{"supportsToolUse":false}`, "http://127.0.0.1:45131", "127.0.0.1:9")
	req.AddCookie(cookies[0])
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	assert.Equal(t, "/v1/model-profiles/deepseek%2Fdeepseek-chat", gotEscaped)
	assert.Equal(t, "/v1/model-profiles/deepseek/deepseek-chat", gotPath)
}

// TestUnauthenticatedBodyIsBoundedBeforeItIsBuffered covers the only routes a
// caller without a session can use to make the gate read a body it chooses the
// size of. The point is not the status code alone: it is that an unbounded body
// is refused before it is pulled into memory, so the test counts what the handler
// actually read instead of trusting the size of a string it built itself.
func TestUnauthenticatedBodyIsBoundedBeforeItIsBuffered(t *testing.T) {
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, "config"), 0o700))
	gate := &Gate{HomeDir: home, StaticDir: t.TempDir(), Port: "45131"}
	handler := gate.handler()

	const bodySize = 1 << 20 // 16x the cap: a handler that read it all would show it.
	for _, target := range []string{"/api/auth/login", "/api/auth/setup"} {
		// A valid JSON prefix that never closes: the decoder keeps consuming while
		// it looks for the end of the string, which is the shape a body cap has to
		// stop. Padding that is already invalid JSON would be rejected at byte one
		// and prove nothing about the cap.
		body := &countingBody{remaining: bodySize, prefix: []byte(`{"password":"`)}
		// httptest.NewRequest only derives ContentLength for a few reader types,
		// so this arrives without one: MaxBytesReader has to stop it while it is
		// being read, not before.
		request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:45131"+target, body)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", "http://127.0.0.1:45131")
		request.RemoteAddr = "127.0.0.1:9"
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)

		assert.Equal(t, http.StatusRequestEntityTooLarge, response.Code, target)
		assert.LessOrEqual(t, body.read, maxAuthBodyBytes+4096,
			"%s read %d bytes of a %d byte body", target, body.read, bodySize)
	}

	// A declared length is refused without reading anything at all.
	declared := strings.NewReader(`{"password":"` + strings.Repeat("a", int(maxAuthBodyBytes)) + `"}`)
	declaredRequest := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:45131/api/auth/login", declared)
	declaredRequest.Header.Set("Content-Type", "application/json")
	declaredRequest.Header.Set("Origin", "http://127.0.0.1:45131")
	declaredRequest.RemoteAddr = "127.0.0.1:9"
	declaredResponse := httptest.NewRecorder()
	handler.ServeHTTP(declaredResponse, declaredRequest)
	assert.Equal(t, http.StatusRequestEntityTooLarge, declaredResponse.Code)

	// Malformed JSON is a bad request, not an oversized one.
	malformed := gateRequest(http.MethodPost, "/api/auth/setup", "{", "http://127.0.0.1:45131", "127.0.0.1:9")
	malformedResponse := httptest.NewRecorder()
	handler.ServeHTTP(malformedResponse, malformed)
	assert.Equal(t, http.StatusBadRequest, malformedResponse.Code)

	// bcrypt refuses anything past 72 bytes. That is the caller's mistake, so it
	// has to read as one instead of surfacing as a 500 from the hasher.
	long := gateRequest(http.MethodPost, "/api/auth/setup", `{"password":"`+strings.Repeat("a", 80)+`"}`,
		"http://127.0.0.1:45131", "127.0.0.1:9")
	longResponse := httptest.NewRecorder()
	handler.ServeHTTP(longResponse, long)
	assert.Equal(t, http.StatusBadRequest, longResponse.Code)

	// A readable body still reaches the handler: setup is loopback-only and the
	// password it accepts has to get through the same path.
	setup := gateRequest(http.MethodPost, "/api/auth/setup", `{"password":"test-password"}`, "http://127.0.0.1:45131", "127.0.0.1:9")
	setupResponse := httptest.NewRecorder()
	handler.ServeHTTP(setupResponse, setup)
	require.Equal(t, http.StatusOK, setupResponse.Code, setupResponse.Body.String())
}

// countingBody yields a body of variable content and records how much a handler
// actually pulled, which is the property a body cap is supposed to provide.
type countingBody struct {
	remaining int
	prefix    []byte
	read      int64
}

func (b *countingBody) Read(p []byte) (int, error) {
	if len(b.prefix) > 0 {
		n := copy(p, b.prefix)
		b.prefix = b.prefix[n:]
		b.read += int64(n)
		return n, nil
	}
	if b.remaining == 0 {
		return 0, io.EOF
	}
	n := len(p)
	if n > b.remaining {
		n = b.remaining
	}
	for i := 0; i < n; i++ {
		p[i] = 'a'
	}
	b.remaining -= n
	b.read += int64(n)
	return n, nil
}
