package config

import (
	"encoding/json"
	"strings"
	"time"
)

const (
	DefaultListenHost = "127.0.0.1"
	// DefaultListenPort uses 24181 so this gateway can run alongside any other
	// local proxy bound to port 24180 without fighting for a socket.
	DefaultListenPort = 24181
	// CurrentSchemaVer 2 moved the default port off 24180; schema 1 vaults are
	// migrated on load.
	CurrentSchemaVer = 2
	// LegacyListenPort is the port schema 1 vaults used. A vault that still
	// stores it is migrated onto DefaultListenPort exactly once.
	LegacyListenPort = 24180
)

type Config struct {
	SchemaVersion int               `json:"schemaVersion"`
	Server        ServerConfig      `json:"server"`
	Providers     []ProviderConfig  `json:"providers"`
	Routing       RoutingConfig     `json:"routing"`
	Guardrails    GuardrailConfig   `json:"guardrails"`
	Antigravity   AntigravityConfig `json:"antigravity"`
	Update        UpdateConfig      `json:"update"`
	UpdatedAt     time.Time         `json:"updatedAt,omitempty"`
}

type ServerConfig struct {
	Host             string `json:"host"`
	Port             int    `json:"port"`
	ProxyURL         string `json:"proxyUrl,omitempty"`         // Optional outbound proxy URL (http, https, socks5, socks5h)
	AllowInsecureLAN bool   `json:"allowInsecureLan,omitempty"` // Explicit opt-in for http:// LAN upstreams
	ReadTimeoutSec   int    `json:"readTimeoutSec"`
	WriteTimeoutSec  int    `json:"writeTimeoutSec"`
	UpstreamTimeout  int    `json:"upstreamTimeoutSec"`
	LogPrompts       bool   `json:"logPrompts"` // Always false by default for privacy
}

// MarshalJSON redacts any password in ProxyURL so API responses never expose
// proxy credentials while preserving the readable proxy endpoint.
func (s ServerConfig) MarshalJSON() ([]byte, error) {
	type serverAlias ServerConfig
	out := serverAlias(s)
	out.ProxyURL = MaskProxyURL(s.ProxyURL)
	return json.Marshal(out)
}

// KeyRotationMode selects which stored API key a request uses.
type KeyRotationMode string

const (
	// KeyRotationRoundRobin cycles through keys in order.
	KeyRotationRoundRobin KeyRotationMode = "round-robin"
	// KeyRotationRandom picks a key at random for each request.
	KeyRotationRandom KeyRotationMode = "random"
)

// IsValidKeyRotation reports whether m is a supported rotation mode.
func (m KeyRotationMode) IsValid() bool {
	return m == KeyRotationRoundRobin || m == KeyRotationRandom
}

// KeyEntry is one API key in a provider's pool. The raw value is only exposed
// at the outbound boundary; JSON marshaling always emits the masked preview.
type KeyEntry struct {
	ID        string       `json:"id"`
	Label     string       `json:"label,omitempty"`
	Key       SecretString `json:"key"`
	CreatedAt time.Time    `json:"createdAt,omitempty"`
}

type ProviderConfig struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Enabled       bool              `json:"enabled"`
	API           string            `json:"api"`            // only "openai-compatible" in this plugin
	BaseURL       string            `json:"baseUrl"`        // e.g., https://api.example.com
	AuthType      string            `json:"auth"`           // "bearer" or "none"
	APIKey        SecretString      `json:"apiKey"`         // Legacy single key; migrated into Keys on load
	Keys          []KeyEntry        `json:"keys,omitempty"` // Key pool; empty falls back to APIKey
	KeyRotation   KeyRotationMode   `json:"keyRotation,omitempty"`
	AccountID     string            `json:"accountId,omitempty"` // Unused by Kira; kept for vault compatibility
	CustomHeaders map[string]string `json:"customHeaders,omitempty"`
	Source        string            `json:"source,omitempty"` // "kira"
	Models        []ModelConfig     `json:"models"`
}

// EffectiveKeys returns the usable key ring: the pool when populated, else the
// legacy single key. Empty values are skipped.
func (p ProviderConfig) EffectiveKeys() []KeyEntry {
	out := make([]KeyEntry, 0, len(p.Keys)+1)
	for _, k := range p.Keys {
		if !k.Key.IsEmpty() {
			out = append(out, k)
		}
	}
	if len(out) == 0 && !p.APIKey.IsEmpty() {
		out = append(out, KeyEntry{ID: "legacy", Key: p.APIKey})
	}
	return out
}

// HasKeys reports whether at least one usable API key exists.
func (p ProviderConfig) HasKeys() bool {
	return len(p.EffectiveKeys()) > 0
}

// RotationMode returns the configured rotation, defaulting to round-robin.
func (p ProviderConfig) RotationMode() KeyRotationMode {
	if p.KeyRotation.IsValid() {
		return p.KeyRotation
	}
	return KeyRotationRoundRobin
}

// AddKey appends a key to the pool, de-duplicating identical values. When the
// legacy single key is still the only credential it is promoted into the pool
// first so the new key joins a real ring.
func (p *ProviderConfig) AddKey(entry KeyEntry) {
	if !p.APIKey.IsEmpty() && len(p.Keys) == 0 {
		p.Keys = append(p.Keys, KeyEntry{ID: "legacy", Key: p.APIKey})
		p.APIKey = SecretString{}
	}
	want := entry.Key.Expose()
	for _, k := range p.Keys {
		if k.Key.Expose() == want {
			return
		}
	}
	p.Keys = append(p.Keys, entry)
}

// RemoveKey drops one pool entry and reports whether it existed.
func (p *ProviderConfig) RemoveKey(id string) bool {
	for i := range p.Keys {
		if p.Keys[i].ID == id {
			p.Keys = append(p.Keys[:i], p.Keys[i+1:]...)
			return true
		}
	}
	return false
}

// MarshalJSON redacts CustomHeaders values alongside SecretString APIKey so
// public API/JSON responses never disclose bearer tokens or custom auth headers.
func (p ProviderConfig) MarshalJSON() ([]byte, error) {
	type providerAlias ProviderConfig
	out := providerAlias(p)
	if len(p.CustomHeaders) > 0 {
		masked := make(map[string]string, len(p.CustomHeaders))
		for k, v := range p.CustomHeaders {
			if strings.TrimSpace(v) != "" {
				masked[k] = NewSecret(v).Masked()
			} else {
				masked[k] = v
			}
		}
		out.CustomHeaders = masked
	}
	return json.Marshal(out)
}

// NormalizeAPIType maps common provider API dialect aliases to the canonical
// values accepted by ValidateConfig ("openai-compatible").
func NormalizeAPIType(api string) string {
	switch strings.ToLower(strings.TrimSpace(api)) {
	case "", "openai", "openai-compatible", "openai-completions", "chat-completions":
		return "openai-compatible"
	default:
		return strings.TrimSpace(api)
	}
}

type ThinkingConfig struct {
	Mode         string   `json:"mode"`         // "anthropic-adaptive", "enabled", "off"
	Efforts      []string `json:"efforts"`      // e.g., ["minimal","low","medium","high","xhigh","max"]
	DefaultLevel string   `json:"defaultLevel"` // e.g., "high"
	BudgetTokens int      `json:"budgetTokens,omitempty"`
}

type ModelPricingConfig struct {
	InputPerM       float64 `json:"inputPerM"`
	OutputPerM      float64 `json:"outputPerM"`
	CacheReadPerM   float64 `json:"cacheReadPerM"`
	CacheCreatePerM float64 `json:"cacheCreatePerM,omitempty"`
}

type ModelConfig struct {
	ID                string              `json:"id"`    // Upstream model ID, e.g., "MiniMax-M3.1-Flash"
	Alias             string              `json:"alias"` // Short alias exposed to Antigravity, e.g., "minimax-m3.1-flash"
	Name              string              `json:"name"`  // Human-readable name
	IconSVG           string              `json:"iconSvg,omitempty"`
	IconURL           string              `json:"iconUrl,omitempty"`
	Enabled           bool                `json:"enabled"`
	Hidden            bool                `json:"hidden,omitempty"` // Keep routable (fallbackOrder/tierMap/subagentRoutes) but omit from the Antigravity catalog and settings.json
	Inputs            []string            `json:"inputs"`           // ["text"], ["text","image","video"]
	Reasoning         bool                `json:"reasoning"`
	Thinking          ThinkingConfig      `json:"thinking"`
	ContextWindow     int                 `json:"contextWindow"`
	MaxTokens         int                 `json:"maxTokens"`
	DefaultMaxOut     int                 `json:"defaultMaxOut"` // Safe default max_tokens when client omits it
	SupportsTools     bool                `json:"supportsTools"`
	Roles             []string            `json:"roles,omitempty"`    // Optional: ["orchestrator","executor"]; empty allows both
	Priority          int                 `json:"priority,omitempty"` // Lower = preferred for tie-break
	Tags              []string            `json:"tags,omitempty"`     // e.g., ["unlimited", "fast"]
	PreserveReasoning bool                `json:"preserveReasoning,omitempty"`
	CompactionEffort  string              `json:"compactionEffort,omitempty"`
	SystemPrompt      string              `json:"systemPrompt,omitempty"`
	Pricing           *ModelPricingConfig `json:"pricing,omitempty"`
}

// AllowsRole reports whether the model is permitted in the given Orchestrator
// role ("orchestrator" or "executor"). When Roles is empty, both are allowed.
func (m ModelConfig) AllowsRole(role string) bool {
	if len(m.Roles) == 0 {
		return true
	}
	for _, r := range m.Roles {
		if strings.EqualFold(strings.TrimSpace(r), role) {
			return true
		}
	}
	return false
}

func (m ModelConfig) SupportsMedia(kind string) bool {
	for _, in := range m.Inputs {
		if in == kind {
			return true
		}
	}
	return false
}

type SubagentRouteConfig struct {
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

type RoutingConfig struct {
	DefaultModel           string                         `json:"defaultModel"` // "provider/model" or alias
	TierMap                map[string]string              `json:"tierMap"`      // flash, flash_lite, pro -> "provider/model"
	SubagentRoutes         map[string]SubagentRouteConfig `json:"subagentRoutes,omitempty"`
	SubagentRoutingEnabled *bool                          `json:"subagentRoutingEnabled,omitempty"`
	BackgroundGuard        bool                           `json:"backgroundGuard"`  // Detect title/compact/btw -> route to fast model + low effort
	BackgroundModel        string                         `json:"backgroundModel"`  // e.g., "minimax/MiniMax-M3.1-Flash"
	BackgroundEffort       string                         `json:"backgroundEffort"` // e.g., "minimal"
	CompactionEffort       string                         `json:"compactionEffort,omitempty"`
	MultimodalAutoRoute    bool                           `json:"multimodalAutoRoute"` // Auto-route image/video requests to multimodal model
	MultimodalModel        string                         `json:"multimodalModel"`     // e.g., "qwen/qwen4-max"
	FallbackEnabled        bool                           `json:"fallbackEnabled"`
	FallbackOrder          []string                       `json:"fallbackOrder"`                // Ordered list of "provider/model"
	FallbackOnStatuses     []string                       `json:"fallbackOnStatuses,omitempty"` // Extra upstream statuses that continue to the next fallback: "400".."599", "4xx", "5xx", "any". Empty keeps transport errors, 5xx, 429, 408 and context-budget overflow
	PromptCacheControl     bool                           `json:"promptCacheControl"`           // Inject Anthropic ephemeral cache_control breakpoints
}

type GuardrailConfig struct {
	MaxRequestsPerMinute int `json:"maxRequestsPerMinute"` // Anti-runaway-loop protection per minute
	MaxConcurrent        int `json:"maxConcurrent"`        // Concurrent upstream requests cap
	BreakerFailureLimit  int `json:"breakerFailureLimit"`  // Consecutive 5xx/network failures before tripping breaker
	BreakerCooldownSec   int `json:"breakerCooldownSec"`   // Cooldown duration before half-open probe
	MaxRetries           int `json:"maxRetries"`           // Transient retry count (5xx/429)
}

type AntigravityConfig struct {
	SettingsPath    string `json:"settingsPath"`              // Default: ~/.gemini/antigravity-cli/settings.json
	IDESettingsPath string `json:"ideSettingsPath,omitempty"` // Antigravity IDE user settings.json (auto-detected when empty)
	// HubSettingsPath is the settings.json read by the `agy --hub` process the
	// Antigravity IDE 2.9+ extension spawns (app_data_dir=antigravity).
	// Default: ~/.gemini/antigravity/settings.json.
	HubSettingsPath   string `json:"hubSettingsPath,omitempty"`
	ExposeTierAliases bool   `json:"exposeTierAliases"` // Also register byom-fast / byom-pro smart aliases
	ModelPrefix       string `json:"modelPrefix"`       // Prefix in Antigravity model picker, e.g., "byom/"
	// UnlockOrchestrator injects Antigravity's tier-gated "Orchestrator" mode
	// selector (gemini-pro-orchestrator) into the model catalog so accounts
	// whose catalog lacks it (e.g., free tiers) can use Orchestrator/Executor
	// with Kira models. Opt-in; off by default. When on, Kira models also lead
	// the orchestrator/executor role lists so they become the silent defaults.
	UnlockOrchestrator bool `json:"unlockOrchestrator"`
	// ExtraOrchestrators appends native model IDs (e.g. "gemini-4-hydrogen")
	// to Antigravity's orchestrator-model-roles orchestrators allowlist.
	ExtraOrchestrators []string `json:"extraOrchestrators,omitempty"`
	SyncedModels       []string `json:"syncedModels,omitempty"`
	EnableContextTrim  bool     `json:"enableContextTrim,omitempty"`
}

const (
	DefaultUpdateMode               = "notify"
	DefaultUpdateCheckIntervalHours = 6
	MinUpdateCheckIntervalHours     = 1
	MaxUpdateCheckIntervalHours     = 168
)

type UpdateConfig struct {
	Mode               string `json:"mode"`
	CheckIntervalHours int    `json:"checkIntervalHours"`
}

// IsSubagentEffortSupported reports whether a normalized subagent effort can be applied.
func IsSubagentEffortSupported(effort string) bool {
	switch effort {
	case "", "off", "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
		return true
	default:
		return false
	}
}

func boolPtr(value bool) *bool { return &value }

func (r RoutingConfig) SubagentRoutingActive() bool {
	return r.SubagentRoutingEnabled == nil || *r.SubagentRoutingEnabled
}

func DefaultConfig() Config {
	return Config{
		SchemaVersion: CurrentSchemaVer,
		Server: ServerConfig{
			Host:             DefaultListenHost,
			Port:             DefaultListenPort,
			AllowInsecureLAN: false,
			ReadTimeoutSec:   60,
			WriteTimeoutSec:  600,
			UpstreamTimeout:  300,
			LogPrompts:       false,
		},
		// A fresh vault already carries the single managed provider so Studio
		// and the CLI can render it before any key exists. It stays disabled
		// until a key is saved.
		Providers: []ProviderConfig{{
			ID:       DefaultKiraProviderID,
			Name:     "Kira AI",
			Enabled:  false,
			API:      "openai-compatible",
			BaseURL:  DefaultKiraBaseURL,
			AuthType: "bearer",
			Source:   "kira",
		}},
		Routing: RoutingConfig{
			SubagentRoutingEnabled: boolPtr(true),
			TierMap: map[string]string{
				"flash":      "",
				"flash_lite": "",
				"pro":        "",
			},
			SubagentRoutes:      map[string]SubagentRouteConfig{},
			BackgroundGuard:     true,
			BackgroundEffort:    "minimal",
			MultimodalAutoRoute: true,
			FallbackEnabled:     true,
			FallbackOrder:       []string{},
			PromptCacheControl:  true,
		},
		Guardrails: GuardrailConfig{
			MaxRequestsPerMinute: 120,
			MaxConcurrent:        12,
			BreakerFailureLimit:  5,
			BreakerCooldownSec:   30,
			MaxRetries:           1,
		},
		Antigravity: AntigravityConfig{
			ExposeTierAliases: false,
			ModelPrefix:       "",
		},
		Update: UpdateConfig{
			Mode:               DefaultUpdateMode,
			CheckIntervalHours: DefaultUpdateCheckIntervalHours,
		},
	}
}

// AutoConfigureSmartRouting picks sensible tier, background, multimodal, and
// fallback routes based on the available enabled models.
func AutoConfigureSmartRouting(cfg *Config) {
	var fastRef, proRef, multiRef string
	var allRefs []string

	for _, p := range cfg.Providers {
		if !p.Enabled {
			continue
		}
		for _, m := range p.Models {
			if !m.Enabled {
				continue
			}
			ref := p.ID + "/" + m.ID
			allRefs = append(allRefs, ref)
			lower := strings.ToLower(m.ID + " " + m.Name)

			if m.SupportsMedia("image") || m.SupportsMedia("video") {
				if multiRef == "" {
					multiRef = ref
				}
			}
			isFast := strings.Contains(lower, "flash") || strings.Contains(lower, "lite") || strings.Contains(lower, "fast") || strings.Contains(lower, "haiku")
			isPro := !isFast && (strings.Contains(lower, "-max") || strings.Contains(lower, " max") || strings.Contains(lower, "pro") || strings.Contains(lower, "opus") || strings.Contains(lower, "sonnet"))
			if isFast {
				if fastRef == "" {
					fastRef = ref
				}
			}
			if isPro {
				if proRef == "" {
					proRef = ref
				}
			}
		}
	}

	if len(allRefs) == 0 {
		return
	}
	if fastRef == "" {
		fastRef = allRefs[0]
	}
	if proRef == "" {
		if len(allRefs) > 1 {
			proRef = allRefs[1]
		} else {
			proRef = allRefs[0]
		}
	}
	if multiRef == "" {
		multiRef = proRef
	}

	if cfg.Routing.TierMap == nil {
		cfg.Routing.TierMap = map[string]string{}
	}
	if cfg.Routing.DefaultModel == "" {
		cfg.Routing.DefaultModel = fastRef
	}
	if cfg.Routing.TierMap["flash"] == "" {
		cfg.Routing.TierMap["flash"] = fastRef
	}
	if cfg.Routing.TierMap["flash_lite"] == "" {
		cfg.Routing.TierMap["flash_lite"] = fastRef
	}
	if cfg.Routing.TierMap["pro"] == "" {
		cfg.Routing.TierMap["pro"] = proRef
	}
	if cfg.Routing.BackgroundModel == "" {
		cfg.Routing.BackgroundModel = fastRef
	}
	if cfg.Routing.BackgroundEffort == "" {
		cfg.Routing.BackgroundEffort = "minimal"
	}
	if cfg.Routing.MultimodalModel == "" {
		cfg.Routing.MultimodalModel = multiRef
	}
	if len(cfg.Routing.FallbackOrder) == 0 {
		cfg.Routing.FallbackOrder = allRefs
	}
}
