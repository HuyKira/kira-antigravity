package router

import (
	"fmt"
	"sync"
	"time"

	"kira-antigravity/internal/config"
)

type BreakerState string

const (
	BreakerClosed   BreakerState = "closed"
	BreakerOpen     BreakerState = "open"
	BreakerHalfOpen BreakerState = "half-open"
)

type ProviderHealth struct {
	ProviderID          string       `json:"providerId"`
	State               BreakerState `json:"state"`
	ConsecutiveFailures int          `json:"consecutiveFailures"`
	LastError           string       `json:"lastError,omitempty"`
	LastSuccessAt       *time.Time   `json:"lastSuccessAt,omitempty"`
	LastFailureAt       *time.Time   `json:"lastFailureAt,omitempty"`
	OpenUntil           *time.Time   `json:"openUntil,omitempty"`
}

// Guard enforces per-provider circuit breakers, sliding-window rate limits,
// and concurrency caps to prevent runaway agent loops from hammering upstreams.
type Guard struct {
	mu           sync.Mutex
	cfg          config.GuardrailConfig
	breakers     map[string]*providerBreaker
	windowStamps []time.Time
	inFlight     int
}

type providerBreaker struct {
	consecutiveFailures int
	openUntil           time.Time
	probing             bool
	probeStartedAt      time.Time
	lastError           string
	lastSuccessAt       *time.Time
	lastFailureAt       *time.Time
}

// halfOpenProbeTimeout is a safety net: if a half-open probe's terminal outcome
// is never recorded (a code path that forgets to call RecordSuccess /
// RecordFailure / RecordNeutral), the probe slot expires after this long so the
// provider cannot be excluded from routing forever. It is deliberately generous
// because streaming responses may legitimately run for many minutes.
const halfOpenProbeTimeout = 10 * time.Minute

func NewGuard(cfg config.GuardrailConfig) *Guard {
	return &Guard{
		cfg:      cfg,
		breakers: make(map[string]*providerBreaker),
	}
}

func (g *Guard) UpdateConfig(cfg config.GuardrailConfig) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cfg = cfg
}

// Acquire checks global rate-limit and concurrency caps. Returns a release func.
func (g *Guard) Acquire() (func(), error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := time.Now()
	// Prune timestamps older than 60s
	cutoff := now.Add(-time.Minute)
	keep := g.windowStamps[:0]
	for _, ts := range g.windowStamps {
		if ts.After(cutoff) {
			keep = append(keep, ts)
		}
	}
	g.windowStamps = keep

	if g.cfg.MaxRequestsPerMinute > 0 && len(g.windowStamps) >= g.cfg.MaxRequestsPerMinute {
		return nil, fmt.Errorf("guardrail: rate limit exceeded (%d req/min) — runaway loop protection active", g.cfg.MaxRequestsPerMinute)
	}
	if g.cfg.MaxConcurrent > 0 && g.inFlight >= g.cfg.MaxConcurrent {
		return nil, fmt.Errorf("guardrail: concurrency limit reached (%d active requests)", g.cfg.MaxConcurrent)
	}

	g.windowStamps = append(g.windowStamps, now)
	g.inFlight++

	released := false
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if !released {
			released = true
			if g.inFlight > 0 {
				g.inFlight--
			}
		}
	}, nil
}

func (g *Guard) InFlight() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.inFlight
}

func (g *Guard) AllowProvider(providerID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	b, ok := g.breakers[providerID]
	if !ok {
		return true
	}
	if b.openUntil.IsZero() {
		return true
	}
	if time.Now().Before(b.openUntil) {
		return false
	}
	// Half-open state: allow at most one concurrent probe until it completes.
	// If the probe slot has been held longer than halfOpenProbeTimeout, treat it
	// as leaked and grant a fresh probe instead of blocking forever.
	if b.probing && time.Since(b.probeStartedAt) < halfOpenProbeTimeout {
		return false
	}
	b.probing = true
	b.probeStartedAt = time.Now()
	return true
}

func (g *Guard) RecordSuccess(providerID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	b := g.getOrCreate(providerID)
	now := time.Now().UTC()
	b.consecutiveFailures = 0
	b.openUntil = time.Time{}
	b.probing = false
	b.probeStartedAt = time.Time{}
	b.lastError = ""
	b.lastSuccessAt = &now
}

// RecordNeutral releases a half-open probe slot without changing failure
// counts, breaker state, or health timestamps. It must be called for terminal
// outcomes that are neither an upstream failure nor a success (non-retryable
// 4xx responses, client cancellation), otherwise the probe flag would stay set
// forever and permanently exclude the provider from routing.
func (g *Guard) RecordNeutral(providerID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	b, ok := g.breakers[providerID]
	if !ok {
		return
	}
	b.probing = false
	b.probeStartedAt = time.Time{}
}

func (g *Guard) RecordFailure(providerID string, errSummary string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	b := g.getOrCreate(providerID)
	now := time.Now().UTC()
	b.consecutiveFailures++
	b.probing = false
	b.probeStartedAt = time.Time{}
	b.lastFailureAt = &now
	b.lastError = errSummary

	limit := g.cfg.BreakerFailureLimit
	if limit <= 0 {
		limit = 5
	}
	if b.consecutiveFailures >= limit {
		cooldown := time.Duration(g.cfg.BreakerCooldownSec) * time.Second
		if cooldown <= 0 {
			cooldown = 30 * time.Second
		}
		if b.openUntil.IsZero() || !now.Before(b.openUntil) {
			b.openUntil = now.Add(cooldown)
		}
	}
}

func (g *Guard) ResetAll() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, b := range g.breakers {
		b.consecutiveFailures = 0
		b.openUntil = time.Time{}
		b.probing = false
		b.probeStartedAt = time.Time{}
		b.lastError = ""
	}
}

func (g *Guard) Snapshot(providerIDs []string) []ProviderHealth {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	out := make([]ProviderHealth, 0, len(providerIDs))
	for _, pid := range providerIDs {
		h := ProviderHealth{
			ProviderID: pid,
			State:      BreakerClosed,
		}
		if b, ok := g.breakers[pid]; ok {
			h.ConsecutiveFailures = b.consecutiveFailures
			h.LastError = b.lastError
			h.LastSuccessAt = b.lastSuccessAt
			h.LastFailureAt = b.lastFailureAt
			if !b.openUntil.IsZero() {
				if now.Before(b.openUntil) {
					h.State = BreakerOpen
					ou := b.openUntil
					h.OpenUntil = &ou
				} else {
					h.State = BreakerHalfOpen
				}
			}
		}
		out = append(out, h)
	}
	return out
}

func (g *Guard) getOrCreate(providerID string) *providerBreaker {
	b, ok := g.breakers[providerID]
	if !ok {
		b = &providerBreaker{}
		g.breakers[providerID] = b
	}
	return b
}

// SetCooldownElapsedForTest rewinds the breaker's open window so the next
// AllowProvider call treats the cooldown as expired and grants a half-open
// probe. Test-only hook: used by breaker tests here and by the proxy probe
// regression tests in internal/server to avoid waiting out real cooldowns.
func (g *Guard) SetCooldownElapsedForTest(providerID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if b, ok := g.breakers[providerID]; ok {
		b.openUntil = time.Now().Add(-time.Millisecond)
	}
}

// SetProbeAgeForTest backdates the in-flight half-open probe's start time to
// simulate a leaked probe slot whose outcome was never recorded. Test-only.
func (g *Guard) SetProbeAgeForTest(providerID string, age time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if b, ok := g.breakers[providerID]; ok {
		b.probeStartedAt = time.Now().Add(-age)
	}
}
