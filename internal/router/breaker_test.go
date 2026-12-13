package router

import (
	"sync"
	"testing"
	"time"

	"kira-antigravity/internal/config"
)

// tripBreaker drives the provider into the open state, then rewinds openUntil
// so the next AllowProvider call enters half-open and grants a probe.
func tripBreaker(t *testing.T, g *Guard, cfg config.GuardrailConfig, pid string) {
	t.Helper()
	limit := cfg.BreakerFailureLimit
	if limit <= 0 {
		limit = 5
	}
	for i := 0; i < limit; i++ {
		g.RecordFailure(pid, "503 upstream")
	}
	if g.AllowProvider(pid) {
		t.Fatalf("expected provider %s blocked while breaker open", pid)
	}
	g.SetCooldownElapsedForTest(pid)
}

func TestHalfOpenProbeReleasedOnNeutralOutcome(t *testing.T) {
	cfg := testConfig()
	guard := NewGuard(cfg.Guardrails)
	tripBreaker(t, guard, cfg.Guardrails, "minimax")

	// First half-open probe is granted; concurrent ones are gated.
	if !guard.AllowProvider("minimax") {
		t.Fatalf("expected first half-open probe allowed after cooldown")
	}
	if guard.AllowProvider("minimax") {
		t.Fatalf("expected second concurrent probe blocked")
	}

	// Neutral terminal outcome (e.g. upstream 400/401/404 or client cancel):
	// must release the probe without touching failure counts or health data.
	before := guard.Snapshot([]string{"minimax"})[0]
	guard.RecordNeutral("minimax")
	after := guard.Snapshot([]string{"minimax"})[0]
	if after.ConsecutiveFailures != before.ConsecutiveFailures {
		t.Fatalf("RecordNeutral changed failure count: %d -> %d", before.ConsecutiveFailures, after.ConsecutiveFailures)
	}
	if after.State != BreakerHalfOpen {
		t.Fatalf("expected breaker still half-open after neutral outcome, got %s", after.State)
	}
	if after.LastError != before.LastError {
		t.Fatalf("RecordNeutral changed lastError: %q -> %q", before.LastError, after.LastError)
	}

	// Provider must be probe-able again instead of excluded forever.
	if !guard.AllowProvider("minimax") {
		t.Fatalf("expected provider available for a new probe after RecordNeutral")
	}
	guard.RecordSuccess("minimax")
	if got := guard.Snapshot([]string{"minimax"})[0]; got.State != BreakerClosed || got.ConsecutiveFailures != 0 {
		t.Fatalf("expected breaker closed after successful probe, got %+v", got)
	}
}

func TestRecordNeutralUnknownProviderIsNoop(t *testing.T) {
	guard := NewGuard(config.DefaultConfig().Guardrails)
	guard.RecordNeutral("never-seen")
	if len(guard.breakers) != 0 {
		t.Fatalf("RecordNeutral must not create breaker entries for unknown providers")
	}
}

func TestHalfOpenProbeTimeoutSafetyNet(t *testing.T) {
	cfg := testConfig()
	guard := NewGuard(cfg.Guardrails)
	tripBreaker(t, guard, cfg.Guardrails, "minimax")

	if !guard.AllowProvider("minimax") {
		t.Fatalf("expected first half-open probe allowed")
	}
	// Simulate a probe whose terminal outcome was never recorded (leaked slot).
	guard.SetProbeAgeForTest("minimax", halfOpenProbeTimeout+time.Second)

	if !guard.AllowProvider("minimax") {
		t.Fatalf("expected stale probe slot to expire so provider becomes available again")
	}
	// Fresh probe slot must again gate concurrent probes.
	if guard.AllowProvider("minimax") {
		t.Fatalf("expected concurrent probe blocked while fresh probe in flight")
	}
}

func TestHalfOpenProbeConcurrentRecordSafety(t *testing.T) {
	cfg := testConfig()
	cfg.Guardrails.BreakerFailureLimit = 2
	guard := NewGuard(cfg.Guardrails)
	tripBreaker(t, guard, cfg.Guardrails, "minimax")

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if guard.AllowProvider("minimax") {
				switch i % 3 {
				case 0:
					guard.RecordSuccess("minimax")
				case 1:
					guard.RecordFailure("minimax", "500")
				default:
					guard.RecordNeutral("minimax")
				}
			}
			_ = guard.Snapshot([]string{"minimax"})
		}(i)
	}
	wg.Wait()

	// Whatever the interleaving, the probe slot must not remain stuck: after a
	// final neutral release the provider must be reachable once cooldown passed.
	b := guard.getOrCreate("minimax")
	guard.mu.Lock()
	stuck := b.probing
	guard.mu.Unlock()
	if stuck {
		t.Fatalf("probe flag still set after all goroutines recorded terminal outcomes")
	}
	guard.SetCooldownElapsedForTest("minimax")
	if !guard.AllowProvider("minimax") {
		t.Fatalf("expected provider available after all probes completed")
	}
}
