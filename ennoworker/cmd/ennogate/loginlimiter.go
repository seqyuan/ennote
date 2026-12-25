package main

// Per-IP login rate limiting: failure windows, lockout, and eviction, plus the
// Gate defaults that parameterize it. Kept apart from routing so the lockout
// policy can be read (and tested) on its own.

import (
	"sync"
	"time"
)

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
