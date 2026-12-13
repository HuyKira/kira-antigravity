package config

import (
	"strings"
	"testing"
)

func TestKeyPoolRoundRobinAndRandom(t *testing.T) {
	p := ProviderConfig{
		ID: "kira", Name: "Kira AI", Enabled: true, API: "openai-compatible",
		BaseURL: DefaultKiraBaseURL, AuthType: "bearer",
		Keys: []KeyEntry{
			{ID: "a", Key: NewSecret("key-a")},
			{ID: "b", Key: NewSecret("key-b")},
			{ID: "c", Key: NewSecret("key-c")},
		},
	}

	p.KeyRotation = KeyRotationRoundRobin
	var seq []string
	for i := 0; i < 6; i++ {
		seq = append(seq, p.NextKey().Expose())
	}
	// Six draws must cycle a,b,c twice in order (starting point may vary).
	joined := strings.Join(seq, ",")
	if !strings.Contains("key-a,key-b,key-c,key-a,key-b,key-c,key-b,key-c,key-a,key-b,key-c,key-a,key-c,key-a,key-b,key-c,key-a,key-b", joined) {
		t.Fatalf("round-robin did not cycle in order: %v", seq)
	}
	for i := 1; i < len(seq); i++ {
		if seq[i] == seq[i-1] && strings.Count(joined, "key-a,key-b,key-c") == 0 {
			t.Fatalf("round-robin repeated a key: %v", seq)
		}
	}

	p.KeyRotation = KeyRotationRandom
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		seen[p.NextKey().Expose()] = true
	}
	if len(seen) != 3 {
		t.Fatalf("random selection covered %d of 3 keys: %v", len(seen), seen)
	}
}

func TestKeyPoolFallsBackToLegacyKey(t *testing.T) {
	p := ProviderConfig{ID: "kira", APIKey: NewSecret("legacy-key")}
	if got := p.NextKey().Expose(); got != "legacy-key" {
		t.Fatalf("legacy fallback = %q", got)
	}
	if !p.HasKeys() {
		t.Fatal("HasKeys must see the legacy key")
	}

	empty := ProviderConfig{ID: "kira"}
	if empty.HasKeys() || !empty.NextKey().IsEmpty() {
		t.Fatal("empty provider must report no keys")
	}
}

func TestAddKeyPromotesLegacyAndDeduplicates(t *testing.T) {
	p := ProviderConfig{ID: "kira", APIKey: NewSecret("legacy-key")}
	p.AddKey(KeyEntry{ID: "n1", Key: NewSecret("new-key")})
	if len(p.Keys) != 2 || !p.APIKey.IsEmpty() {
		t.Fatalf("legacy key not promoted: %+v", p.Keys)
	}
	// Same value again must not add a duplicate.
	p.AddKey(KeyEntry{ID: "n2", Key: NewSecret("new-key")})
	if len(p.Keys) != 2 {
		t.Fatalf("duplicate key added: %d entries", len(p.Keys))
	}
	// Removal drops exactly one entry.
	if !p.RemoveKey("legacy") || len(p.Keys) != 1 || p.Keys[0].ID != "n1" {
		t.Fatalf("RemoveKey left %+v", p.Keys)
	}
	if p.RemoveKey("missing") {
		t.Fatal("RemoveKey reported a missing id as removed")
	}
}

func TestKeyRotationDefault(t *testing.T) {
	p := ProviderConfig{ID: "kira"}
	if got := p.RotationMode(); got != KeyRotationRoundRobin {
		t.Fatalf("default rotation = %q", got)
	}
	p.KeyRotation = KeyRotationRandom
	if got := p.RotationMode(); got != KeyRotationRandom {
		t.Fatalf("explicit rotation = %q", got)
	}
}
