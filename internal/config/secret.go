package config

import (
	"encoding/json"
	"strings"
)

// SecretString wraps sensitive credentials so they cannot be accidentally printed
// in logs, fmt formatting, or standard API responses. Call Expose() explicitly
// only when attaching outbound auth headers or persisting to the 0600 vault.
type SecretString struct {
	value string
}

func NewSecret(v string) SecretString {
	return SecretString{value: strings.TrimSpace(v)}
}

// Expose returns the raw secret value. Use only at the final outbound boundary.
func (s SecretString) Expose() string {
	return s.value
}

func (s SecretString) IsEmpty() bool {
	return strings.TrimSpace(s.value) == ""
}

// Masked returns a safe display preview (e.g., "sk-a...9f2e") suitable for UI/logs.
func (s SecretString) Masked() string {
	v := strings.TrimSpace(s.value)
	if v == "" {
		return ""
	}
	if len(v) <= 8 {
		return "••••••••"
	}
	return v[:4] + "••••" + v[len(v)-4:]
}

func (s SecretString) String() string {
	if s.IsEmpty() {
		return ""
	}
	return "[REDACTED]"
}

func (s SecretString) GoString() string {
	return s.String()
}

// MarshalJSON always redacts by default so accidental json.Marshal on config
// structs never leaks raw secrets over HTTP or debug logs.
func (s SecretString) MarshalJSON() ([]byte, error) {
	return json.Marshal(s.Masked())
}

func (s *SecretString) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	s.value = strings.TrimSpace(raw)
	return nil
}

// RedactText removes common bearer/API key patterns from arbitrary error strings.
func RedactText(input string, secrets ...SecretString) string {
	out := input
	for _, sec := range secrets {
		raw := sec.Expose()
		if len(raw) >= 4 {
			out = strings.ReplaceAll(out, raw, "[REDACTED]")
		}
	}
	return out
}
