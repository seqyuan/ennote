package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/runtimeinfo"
	"golang.org/x/crypto/bcrypt"
)

func main() {
	if err := run(); err != nil {
		slog.Error("ennogate stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	home := os.Getenv("ENNOTE_HOME")
	if home == "" {
		userDir, _ := os.UserHomeDir()
		if userDir == "" {
			userDir = "/tmp"
		}
		home = filepath.Join(userDir, ".ennote")
	}
	for _, directory := range []string{"config", "data", "logs"} {
		if err := os.MkdirAll(filepath.Join(home, directory), 0o700); err != nil {
			return fmt.Errorf("create %s directory: %w", directory, err)
		}
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "45131"
	}
	hostname := os.Getenv("ENNOTE_HOSTNAME")
	if hostname == "" {
		hostname = "127.0.0.1"
	}
	access, err := resolveGateAccess(gateAccessInput{
		HomeDir:          home,
		Hostname:         hostname,
		TLSCert:          os.Getenv("ENNOTE_TLS_CERT"),
		TLSKey:           os.Getenv("ENNOTE_TLS_KEY"),
		TLSAutoGEN:       os.Getenv("ENNOTE_TLS_AUTOGEN"),
		AllowLAN:         os.Getenv("ENNOTE_ALLOW_LAN"),
		AllowInsecureLAN: os.Getenv("ENNOTE_ALLOW_INSECURE_LAN"),
	})
	if err != nil {
		return err
	}
	if access.InsecureLAN {
		slog.Warn("LAN access is enabled without TLS; passwords and session cookies travel in plaintext",
			"host", hostname, "port", port,
			"fix", "set ENNOTE_TLS_CERT/ENNOTE_TLS_KEY or restrict ENNOTE_HOSTNAME to loopback")
	}
	staticDir := os.Getenv("ENNOTE_STATIC_DIR")
	if staticDir == "" {
		staticDir = filepath.Join("..", "out")
	}
	if _, err := os.Stat(filepath.Join(staticDir, "index.html")); err != nil {
		return fmt.Errorf("static frontend is unavailable at %s: %w", staticDir, err)
	}

	// Claim the public port before touching the Worker lifecycle.
	listener, err := net.Listen("tcp", net.JoinHostPort(access.Host, port))
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer listener.Close()

	worker, err := startOrReuseWorker(context.Background(), home)
	if err != nil {
		return err
	}
	defer stopManagedWorker(worker, 5*time.Second)

	allowedHosts := parseGateAllowedHosts(os.Getenv("ENNOTE_GATE_ALLOWED_HOSTS"))
	gate := &Gate{
		HomeDir: home, Port: port,
		WorkerURL: worker.state.URL,
		Token:     worker.state.BootstrapToken, StaticDir: staticDir,
		SecureCookie: access.SecureCookie,
		BindHost:     access.Host,
		AllowedHosts: allowedHosts,
	}
	httpServer := newGateHTTPServer(gate.handler())
	logAccessPosture(access, port, len(allowedHosts))
	slog.Info("ennogate ready",
		"url", access.Scheme()+"://"+net.JoinHostPort(access.Host, port),
		"scheme", access.Scheme(), "host", access.Host, "tls", access.TLS,
		"insecureLan", access.InsecureLAN, "worker", worker.state.URL)

	serverErrors := make(chan error, 1)
	go func() {
		if access.TLS {
			serverErrors <- httpServer.ServeTLS(listener, access.TLSCert, access.TLSKey)
			return
		}
		serverErrors <- httpServer.Serve(listener)
	}()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)

	var runErr error
	select {
	case sig := <-signals:
		slog.Info("shutting down", "signal", sig)
	case err := <-serverErrors:
		if !errors.Is(err, http.ErrServerClosed) {
			runErr = err
		}
	case <-worker.exited:
		runErr = fmt.Errorf("ennoworker exited unexpectedly: %w", worker.exitError())
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil && runErr == nil {
		runErr = err
	}
	return runErr
}

// newGateHTTPServer builds the gate's HTTP server. ReadTimeout stays 0: it
// bounds the whole request, body included, and a fixed cap cut slow multipart
// uploads (image attachments) mid-stream. Header arrival is still bounded by
// ReadHeaderTimeout; WriteTimeout is 0 so SSE streams are never cut.
func newGateHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler: handler, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 0, WriteTimeout: 0, IdleTimeout: 90 * time.Second,
	}
}

type managedWorker struct {
	state   *runtimeinfo.WorkerState
	process *os.Process
	exited  <-chan struct{}
	errMu   sync.Mutex
	err     error
}

func (w *managedWorker) exitError() error {
	w.errMu.Lock()
	defer w.errMu.Unlock()
	return w.err
}

func workerStatePath(home string) string {
	return filepath.Join(home, "runtime", "worker-state.json")
}

func startOrReuseWorker(ctx context.Context, home string) (*managedWorker, error) {
	statePath := workerStatePath(home)
	state, err := runtimeinfo.Load(statePath)
	if err == nil {
		if !processAlive(state.PID) {
			_ = os.Remove(statePath)
		} else {
			if err := probeWorker(ctx, state); err != nil {
				return nil, fmt.Errorf("refuse to replace live ennoworker with invalid state: %w", err)
			}
			process, findErr := os.FindProcess(state.PID)
			if findErr != nil {
				return nil, fmt.Errorf("attach to ennoworker: %w", findErr)
			}
			return &managedWorker{state: state, process: process}, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		_ = os.Remove(statePath)
	}

	token, err := generateToken()
	if err != nil {
		return nil, err
	}
	workerPath, workerArgs, err := findWorker(home)
	if err != nil {
		return nil, err
	}
	command := exec.Command(workerPath, workerArgs...)
	command.Env = append(os.Environ(),
		"ENNOTE_HOME="+home,
		"ENNOTE_PORT=0",
		"ENNOTE_BOOTSTRAP_TOKEN="+token,
	)
	command.Stdout = os.Stderr
	workerStderr, err := command.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("capture ennoworker stderr: %w", err)
	}
	if err := command.Start(); err != nil {
		return nil, fmt.Errorf("start ennoworker: %w", err)
	}
	worker := &managedWorker{process: command.Process}
	exited := make(chan struct{})
	worker.exited = exited
	go func() {
		worker.errMu.Lock()
		worker.err = command.Wait()
		worker.errMu.Unlock()
		close(exited)
	}()
	go func() {
		scanner := bufio.NewScanner(workerStderr)
		for scanner.Scan() {
			slog.Info(scanner.Text(), "component", "worker")
		}
	}()

	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			stopManagedWorker(worker, 5*time.Second)
			return nil, ctx.Err()
		case <-worker.exited:
			return nil, fmt.Errorf("ennoworker exited prematurely: %w", worker.exitError())
		case <-deadline.C:
			stopManagedWorker(worker, 5*time.Second)
			return nil, errors.New("ennoworker failed to start within 30s")
		case <-ticker.C:
			state, loadErr := runtimeinfo.Load(statePath)
			if loadErr != nil || state.PID != command.Process.Pid || state.BootstrapToken != token {
				continue
			}
			if probeErr := probeWorker(ctx, state); probeErr != nil {
				continue
			}
			worker.state = state
			return worker, nil
		}
	}
}

func stopManagedWorker(worker *managedWorker, timeout time.Duration) {
	if worker == nil || worker.process == nil {
		return
	}
	if worker.exited != nil {
		select {
		case <-worker.exited:
			return
		default:
		}
	}
	_ = worker.process.Signal(syscall.SIGTERM)
	if worker.exited != nil {
		select {
		case <-worker.exited:
			return
		case <-time.After(timeout):
			_ = worker.process.Kill()
			<-worker.exited
			return
		}
	}
	deadline := time.Now().Add(timeout)
	for processAlive(worker.process.Pid) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if processAlive(worker.process.Pid) {
		_ = worker.process.Kill()
	}
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	process, err := os.FindProcess(pid)
	return err == nil && process.Signal(syscall.Signal(0)) == nil
}

func probeWorker(ctx context.Context, state *runtimeinfo.WorkerState) error {
	if err := validateLoopbackWorkerURL(state.URL); err != nil {
		return err
	}
	client := &http.Client{Timeout: 3 * time.Second}
	readyRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, state.URL+"/v1/health/ready", nil)
	if err != nil {
		return err
	}
	readyResponse, err := client.Do(readyRequest)
	if err != nil {
		return fmt.Errorf("worker readiness: %w", err)
	}
	defer readyResponse.Body.Close()
	if readyResponse.StatusCode != http.StatusOK {
		return fmt.Errorf("worker readiness returned HTTP %d", readyResponse.StatusCode)
	}

	runtimeRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, state.URL+"/v1/runtime", nil)
	if err != nil {
		return err
	}
	runtimeRequest.Header.Set("Authorization", "Bearer "+state.BootstrapToken)
	runtimeResponse, err := client.Do(runtimeRequest)
	if err != nil {
		return fmt.Errorf("worker identity: %w", err)
	}
	defer runtimeResponse.Body.Close()
	if runtimeResponse.StatusCode != http.StatusOK {
		return fmt.Errorf("worker identity returned HTTP %d", runtimeResponse.StatusCode)
	}
	var envelope struct {
		Data struct {
			InstanceID string `json:"instanceId"`
		} `json:"data"`
	}
	if err := json.NewDecoder(runtimeResponse.Body).Decode(&envelope); err != nil {
		return fmt.Errorf("decode worker identity: %w", err)
	}
	if envelope.Data.InstanceID != state.InstanceID {
		return errors.New("worker instance identity does not match state")
	}
	return nil
}

func validateLoopbackWorkerURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "http" || parsed.User != nil {
		return errors.New("worker URL is invalid")
	}
	address := net.ParseIP(parsed.Hostname())
	if address == nil || !address.IsLoopback() {
		return errors.New("worker URL must use a loopback IP address")
	}
	if parsed.Port() == "" || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return errors.New("worker URL contains unsupported components")
	}
	return nil
}

type Gate struct {
	HomeDir          string
	Port             string
	WorkerURL        string
	Token            string
	StaticDir        string
	LoginMaxFailures int
	LoginLockout     time.Duration
	SecureCookie     bool
	// BindHost is the configured listen host; the host guard only uses it to
	// advertise a reachable address when it rejects a request.
	BindHost string
	// AllowedHosts are DNS names from ENNOTE_GATE_ALLOWED_HOSTS, already
	// normalized by parseGateAllowedHosts.
	AllowedHosts []string
	Now          func() time.Time
	mu           sync.Mutex
	proxy        *httputil.ReverseProxy
	proxyReady   bool
	logins       loginLimiter
	sessionsOnce sync.Once
	sessions     *gateSessions
}

type contextKey struct{ name string }

var authKey = contextKey{"authenticated"}

func (g *Gate) handler() http.Handler {
	mux := http.NewServeMux()

	// Authentication is owned entirely by ennogate.
	mux.HandleFunc("GET /setup", g.authPage)
	mux.HandleFunc("GET /login", g.authPage)
	mux.HandleFunc("POST /api/auth/login", g.login)
	mux.HandleFunc("POST /api/auth/logout", g.logout)
	mux.HandleFunc("GET /api/auth/status", g.authStatus)
	mux.HandleFunc("POST /api/auth/setup", g.setupPassword)

	mux.HandleFunc("/api/worker/", g.requireAuth(g.proxyWorker))
	mux.HandleFunc("GET /api/runtime", g.requireAuth(g.runtimeInfo))
	mux.HandleFunc("GET /api/health", g.gateHealth)

	files := http.FileServer(http.Dir(g.StaticDir))
	mux.Handle("/", g.requireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path == "/" || !strings.Contains(path, ".") {
			indexPath := filepath.Join(g.StaticDir, path, "index.html")
			if _, err := os.Stat(indexPath); err == nil {
				http.ServeFile(w, r, indexPath)
				return
			}
			flatPath := filepath.Join(g.StaticDir, strings.TrimPrefix(path, "/")+".html")
			if path != "/" {
				if _, err := os.Stat(flatPath); err == nil {
					http.ServeFile(w, r, flatPath)
					return
				}
			}
			http.ServeFile(w, r, filepath.Join(g.StaticDir, "index.html"))
			return
		}
		files.ServeHTTP(w, r)
	})))

	return g.hostGuard(g.csrfMiddleware(g.bodyLimit(mux)))
}

func (g *Gate) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		passwordHash, configured, authErr := g.authHash()
		if authErr != nil {
			slog.Error("gate auth state unavailable", "error", authErr)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "authentication state is unavailable"})
			return
		}
		if !configured {
			if isAPI(r) {
				writeJSON(w, http.StatusPreconditionRequired, map[string]any{
					"error": map[string]string{"code": "setup_required", "message": "password setup is required"},
				})
				return
			}
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
			return
		}
		sessions := g.boundSessions(passwordHash)
		cookie, err := r.Cookie(g.cookieName())
		if err != nil || !sessions.valid(cookie.Value) {
			if isAPI(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{
					"error": map[string]string{"code": "unauthorized", "message": "login required"},
				})
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

func (g *Gate) authPage(w http.ResponseWriter, r *http.Request) {
	passwordHash, configured, authErr := g.authHash()
	if authErr != nil {
		// The only way back is to fix or remove config/auth.json, so say so in the
		// log rather than serving a bare 500 with nothing behind it.
		slog.Error("gate auth state unavailable", "error", authErr)
		http.Error(w, "authentication state is unavailable", http.StatusInternalServerError)
		return
	}
	if cookie, err := r.Cookie(g.cookieName()); err == nil && configured && g.boundSessions(passwordHash).valid(cookie.Value) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if r.URL.Path == "/setup" && configured {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if r.URL.Path == "/login" && !configured {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	if r.URL.Path == "/setup" && !isLoopbackRequest(r) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, setupDeniedHTML)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, devHTML)
}

func (g *Gate) proxyWorker(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	if !g.proxyReady {
		target, _ := url.Parse(g.WorkerURL)
		g.proxy = httputil.NewSingleHostReverseProxy(target)
		g.proxy.ModifyResponse = func(resp *http.Response) error {
			// Remove worker auth header from responses
			resp.Header.Del("Authorization")
			return nil
		}
		g.proxyReady = true
	}
	p := g.proxy
	g.mu.Unlock()

	// Inject auth token
	r.Header.Set("Authorization", "Bearer "+g.Token)
	// Strip /api/worker from both path forms so an escaped %2F inside a segment
	// (a "provider/model" id) survives to the Worker's single-segment wildcard.
	r.URL.Path = strings.TrimPrefix(r.URL.Path, "/api/worker")
	r.URL.RawPath = strings.TrimPrefix(r.URL.RawPath, "/api/worker")
	if r.URL.Path == "" {
		r.URL.Path = "/"
	}

	// For SSE, don't buffer
	if r.Header.Get("Accept") == "text/event-stream" {
		w.Header().Set("X-Accel-Buffering", "no")
	}

	p.ServeHTTP(w, r)
}

func (g *Gate) login(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if retryAfter, blocked := g.logins.blocked(ip, g.now()); blocked {
		w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())+1))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too many login attempts"})
		return
	}
	var input struct{ Password string }
	if !decodeAuthBody(w, r, &input) {
		return
	}
	passwordHash, configured, authErr := g.authHash()
	if authErr != nil {
		slog.Error("gate auth state unavailable", "error", authErr)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "authentication state is unavailable"})
		return
	}
	if !configured {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "no password set"})
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(input.Password)) != nil {
		g.logins.fail(ip, g.now(), g.lockout(), g.maxFailures())
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "wrong password"})
		return
	}
	g.logins.success(ip)
	token, err := generateToken()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to create login session"})
		return
	}
	sessions := g.boundSessions(passwordHash)
	// Signing in again retires whatever session this browser was carrying: the
	// digest set otherwise grows one entry per login for seven days, with nothing
	// that ever collects them.
	if previous, cookieErr := r.Cookie(g.cookieName()); cookieErr == nil {
		if revokeErr := sessions.revoke(previous.Value); revokeErr != nil {
			slog.Error("gate could not retire the previous session", "error", revokeErr)
		}
	}
	if err := sessions.issue(token); err != nil {
		slog.Error("gate could not record the session", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to create login session"})
		return
	}
	g.setSessionCookie(w, token, int(sessionTTL.Seconds()))
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (g *Gate) logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(g.cookieName()); err == nil && cookie.Value != "" {
		// Logging out has to end the session, not just forget it in this browser:
		// the token on disk stays valid until it expires.
		passwordHash, configured, authErr := g.authHash()
		switch {
		case authErr != nil:
			slog.Error("gate could not read its auth state to revoke the session", "error", authErr)
		case !configured:
		default:
			if revokeErr := g.boundSessions(passwordHash).revoke(cookie.Value); revokeErr != nil {
				slog.Error("gate could not revoke the session", "error", revokeErr)
			}
		}
	}
	g.setSessionCookie(w, "", -1)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (g *Gate) authStatus(w http.ResponseWriter, r *http.Request) {
	passwordHash, configured, authErr := g.authHash()
	if authErr != nil {
		slog.Error("gate auth state unavailable", "error", authErr)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "authentication state is unavailable"})
		return
	}
	requiresPassword := configured
	authenticated := false
	if cookie, err := r.Cookie(g.cookieName()); err == nil && configured {
		authenticated = g.boundSessions(passwordHash).valid(cookie.Value)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"requiresPassword": requiresPassword,
		"authenticated":    authenticated,
	})
}

func (g *Gate) setupPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	if !isLoopbackRequest(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "password setup must be completed from localhost"})
		return
	}
	authFile := filepath.Join(g.HomeDir, "config", "auth.json")
	if _, err := os.Stat(authFile); err == nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "password already set"})
		return
	}
	var input struct{ Password string }
	if !decodeAuthBody(w, r, &input) {
		return
	}
	if len(input.Password) < minPasswordLength || len(input.Password) > maxPasswordLength {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "password must be between 8 and 72 bytes"})
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to hash password"})
		return
	}
	if err := os.MkdirAll(filepath.Dir(authFile), 0o700); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to prepare authentication state"})
		return
	}
	encoded, err := json.Marshal(map[string]string{"hash": string(hash)})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to encode password"})
		return
	}
	// The Stat above is a fast path, not the guard: two concurrent setups can
	// both pass it before either writes. O_EXCL makes the create itself the
	// single-shot decision, so exactly one racer wins and the loser gets the
	// same 409 as a late arrival.
	if err := writeAuthFileExclusive(authFile, encoded); err != nil {
		if errors.Is(err, os.ErrExist) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "password already set"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to save password"})
		return
	}
	// A new password is a new session epoch. Setting one after deleting auth.json
	// is the only way to reset a forgotten password, and it must not leave the old
	// password's sessions working.
	slog.Info("gate password set; previous sessions invalidated",
		"sessions", g.boundSessions(string(hash)).count())
	writeJSON(w, http.StatusOK, map[string]any{"status": "password set"})
}

// writeAuthFileExclusive creates auth.json only if it does not already exist.
// A failed write or sync removes the file it created: a partial auth.json would
// fail every later decode and block setup forever. Once Sync succeeds the
// password is durable, so a Close error is reported but the file is kept.
func writeAuthFileExclusive(path string, contents []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(contents)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil {
		_ = os.Remove(path)
		if writeErr != nil {
			return writeErr
		}
		return syncErr
	}
	return closeErr
}

func (g *Gate) runtimeInfo(w http.ResponseWriter, r *http.Request) {
	resp, err := httpGet(g.WorkerURL + "/v1/health/ready")
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "worker unreachable"})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "worker is not ready"})
		return
	}
	var body map[string]any
	json.NewDecoder(resp.Body).Decode(&body)
	writeJSON(w, http.StatusOK, map[string]any{
		"worker": body,
		"gate":   map[string]string{"staticDir": g.StaticDir},
	})
}

func (g *Gate) gateHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (g *Gate) csrfMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete {
			origin := r.Header.Get("Origin")
			u, err := url.Parse(origin)
			if origin == "" || err != nil || u.Scheme == "" || u.Host != r.Host {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "CSRF check failed"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// ---- helpers ----

const (
	minPasswordLength    = 8
	maxPasswordLength    = 72 // bcrypt refuses anything longer; report it as a bad request, not a 500
	defaultLoginFailures = 5
	defaultLoginLockout  = 15 * time.Minute

	// A password is a few bytes. The cap exists so a body is refused before it is
	// buffered, not to bound a legitimate request.
	maxAuthBodyBytes int64 = 64 << 10
)

// bodyLimit caps the request bodies the gate reads for itself, for every route
// except the Worker proxy: proxied bodies are streamed to ennoworker, which owns
// its own limits, and capping them here would truncate an upload mid-stream.
// Putting it at the routing layer rather than in each handler means a gate route
// added later is bounded by default instead of by whether its author remembered.
func (g *Gate) bodyLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/worker/") {
			r.Body = http.MaxBytesReader(w, r.Body, maxAuthBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}

// decodeAuthBody reports the failure itself, so login and first-run setup cannot
// drift apart on the status they answer an oversized or malformed body with. The
// cap itself comes from bodyLimit; this only turns the overflow into an answer.
// It is deliberately looser than internal/api's decodeJSONWithLimit: the gate
// reads one known field and does not need unknown-field or multi-value rejection.
func decodeAuthBody(w http.ResponseWriter, r *http.Request, target any) bool {
	// A declared length is refused before a single byte is read. A reader that
	// lies low is still caught by MaxBytesReader while it is being decoded.
	if r.ContentLength > maxAuthBodyBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "request body too large"})
		return false
	}
	if err := json.NewDecoder(r.Body).Decode(target); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "request body too large"})
			return false
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request"})
		return false
	}
	return true
}

func isAPI(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/api/") ||
		r.Header.Get("Accept") == "application/json" ||
		r.Header.Get("Content-Type") == "application/json"
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

func httpGet(url string) (*http.Response, error) {
	client := &http.Client{Timeout: 3 * time.Second}
	return client.Get(url)
}
