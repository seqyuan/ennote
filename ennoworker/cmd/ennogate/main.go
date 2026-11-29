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
		Hostname:         hostname,
		TLSCert:          os.Getenv("ENNOTE_TLS_CERT"),
		TLSKey:           os.Getenv("ENNOTE_TLS_KEY"),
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
	httpServer := &http.Server{
		Handler: gate.handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 0, IdleTimeout: 90 * time.Second,
	}
	if isWildcardBindHost(access.Host) && len(allowedHosts) == 0 {
		slog.Info("LAN access via a hostname requires ENNOTE_GATE_ALLOWED_HOSTS; loopback names and IP literals are always allowed",
			"hint", "ENNOTE_GATE_ALLOWED_HOSTS=ennote.example")
	}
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

type gateAccessInput struct {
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
// while any non-loopback bind requires ENNOTE_ALLOW_LAN=1 plus either a TLS
// certificate pair or an explicit acknowledgment that traffic will be plaintext.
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

func isWildcardBindHost(host string) bool {
	address := net.ParseIP(strings.Trim(strings.TrimSpace(host), "[]"))
	return address != nil && address.IsUnspecified()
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

// hostGuard is the outermost layer: it rejects requests whose Host header cannot
// belong to a legitimate client, before CSRF and authentication run. CSRF only
// compares Origin to r.Host, and isLoopbackRequest only inspects RemoteAddr, so a
// DNS name rebound to 127.0.0.1 satisfies both; pinning Host closes that hole.
func (g *Gate) hostGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := normalizeHost(r.Host)
		if g.allowsHost(host) {
			next.ServeHTTP(w, r)
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": map[string]string{
				"code": "host_not_allowed",
				"message": fmt.Sprintf("host %q is not allowed; access via %s, or set ENNOTE_GATE_ALLOWED_HOSTS",
					host, g.accessURL()),
			},
		})
	})
}

// allowsHost accepts loopback names, any IP literal and explicitly configured DNS
// names. A browser only sends an IP literal as Host when the page origin is that
// same IP, so literals are not a DNS-rebinding surface, and always accepting them
// keeps a broken allowlist from locking the operator out of the gate.
func (g *Gate) allowsHost(host string) bool {
	if host == "" {
		return false
	}
	if isLoopbackHost(host) || net.ParseIP(host) != nil {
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
	return "http://" + net.JoinHostPort(host, g.Port)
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
	// Strip /api/worker prefix
	r.URL.Path = strings.TrimPrefix(r.URL.Path, "/api/worker")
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
	if err := os.WriteFile(authFile, encoded, 0o600); err != nil {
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

type loginRecord struct {
	count       int
	windowStart time.Time
	lockedUntil time.Time
}

type loginLimiter struct {
	mu     sync.Mutex
	failed map[string]loginRecord
}

func (g *Gate) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

func (g *Gate) maxFailures() int {
	if g.LoginMaxFailures > 0 {
		return g.LoginMaxFailures
	}
	return defaultLoginFailures
}

func (g *Gate) lockout() time.Duration {
	if g.LoginLockout > 0 {
		return g.LoginLockout
	}
	return defaultLoginLockout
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

func (l *loginLimiter) blocked(ip string, now time.Time) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec := l.failed[ip]
	if now.Before(rec.lockedUntil) {
		return rec.lockedUntil.Sub(now), true
	}
	return 0, false
}

func (l *loginLimiter) fail(ip string, now time.Time, lockout time.Duration, maxFailures int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed == nil {
		l.failed = map[string]loginRecord{}
	}
	// Evict records whose window and lockout are both long past. Without this,
	// a spray of source IPs grows the map forever: entries only left on success.
	for key, rec := range l.failed {
		if now.After(rec.lockedUntil) && now.Sub(rec.windowStart) > 2*lockout {
			delete(l.failed, key)
		}
	}
	rec := l.failed[ip]
	if now.After(rec.lockedUntil) && (rec.windowStart.IsZero() || now.Sub(rec.windowStart) > lockout) {
		rec = loginRecord{windowStart: now}
	}
	if rec.windowStart.IsZero() {
		rec.windowStart = now
	}
	rec.count++
	if rec.count >= maxFailures {
		rec.lockedUntil = now.Add(lockout)
	}
	l.failed[ip] = rec
}

func (l *loginLimiter) success(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failed, ip)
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

const devHTML = `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>Ennote</title>
<style>:root{--bg:#0d1117;--bg-secondary:#161b22;--border:#30363d;--text:#e6edf3;--text-dim:#8b949e;--accent:#58a6ff;}
*{box-sizing:border-box;margin:0;padding:0;}
body{background:var(--bg);color:var(--text);font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;display:flex;align-items:center;justify-content:center;height:100vh;}
.welcome{text-align:center;max-width:480px;padding:40px;}
.welcome h1{font-size:24px;margin-bottom:12px;}
.welcome p{color:var(--text-dim);margin-bottom:24px;line-height:1.6;}
.welcome input{width:100%;background:var(--bg-secondary);border:1px solid var(--border);border-radius:6px;padding:10px 14px;color:var(--text);font-size:14px;margin-bottom:12px;outline:none}
.welcome input:focus{border-color:var(--accent)}
.welcome button{width:100%;background:var(--accent);border:none;border-radius:6px;padding:10px;color:#fff;font-size:14px;font-weight:600;cursor:pointer}
.welcome button:hover{filter:brightness(1.1)}
.error{color:#f85149;margin-top:8px;font-size:13px;display:none}
</style></head><body>
<div class="welcome"><h1>Ennote</h1><p>AI-native bioinformatics agent workspace</p>
<div id="setup"><input id="pw" type="password" placeholder="Set a password (min 8 chars) to start"><button onclick="setup()">Set Password</button></div>
<div id="login" style="display:none"><input id="loginpw" type="password" placeholder="Password"><button onclick="login()">Login</button></div>
<div id="error" class="error"></div></div>
<script>
let needs="";
fetch("/api/auth/status").then(r=>r.json()).then(d=>{
  if(d.authenticated){document.body.innerHTML='<div style="text-align:center;padding:60px"><h1>Ennote</h1><p style="color:var(--text-dim)">Loading…</p></div>';window.location="/";return}
  if(d.requiresPassword){document.getElementById("setup").style.display="none";document.getElementById("login").style.display="block"}
});
function setup(){
  const pw=document.getElementById("pw").value;
  if(pw.length<8){showError("Minimum 8 characters");return}
  fetch("/api/auth/setup",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify({password:pw})}).then(r=>r.json()).then(d=>{
    if(d.status==="password set"){document.getElementById("setup").style.display="none";document.getElementById("login").style.display="block"}
    else showError(d.error||"Failed")
  }).catch(e=>showError(e.message))
}
function login(){
  const pw=document.getElementById("loginpw").value;
  fetch("/api/auth/login",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify({password:pw})}).then(r=>r.json()).then(d=>{
    if(d.status==="ok") window.location="/";
    else showError(d.error||"Wrong password")
  }).catch(e=>showError(e.message))
}
function showError(msg){const e=document.getElementById("error");e.textContent=msg;e.style.display="block"}
</script></body></html>`

const setupDeniedHTML = `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>Ennote</title>
<style>:root{--bg:#0d1117;--text:#e6edf3;--text-dim:#8b949e;}
body{background:var(--bg);color:var(--text);font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;display:flex;align-items:center;justify-content:center;height:100vh;margin:0}
.welcome{text-align:center;max-width:480px;padding:40px}
p{color:var(--text-dim);line-height:1.6}
</style></head><body>
<div class="welcome"><h1>Ennote</h1><p>Initial password setup must be completed from this machine (localhost). After that, LAN clients can log in.</p></div>
</body></html>`
