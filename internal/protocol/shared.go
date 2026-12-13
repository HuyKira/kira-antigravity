package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"kira-antigravity/internal/config"
)

// TranslateOptions carries everything the Gemini→upstream translators need.
// This plugin only speaks OpenAI Chat Completions, so the Anthropic/Responses
// specific fields are intentionally gone.
type TranslateOptions struct {
	Model          config.ModelConfig
	Stream         bool
	EffortOverride string       // Non-empty overrides model/client effort (e.g., background guard -> "minimal")
	ReplayCache    *ReplayCache // Optional replay/signature cache; nil uses DefaultReplayCache
	TargetRef      string       // Provider/model identity for session-scoped reasoning replay
	ChatEndpoint   string       // Resolved Chat Completions URL for signature discovery
	// GoogleOpenAICompat is true when the target is Google's OpenAI-compatible
	// surface; that endpoint validates the Gemini thought signature carried on
	// every tool call, so the translator round-trips
	// `extra_content.google.thought_signature` instead of dropping it.
	GoogleOpenAICompat bool
	// ApproxInputTokens is the handler's estimate of the prompt size, used to
	// keep maxOutputTokens within the model's context window.
	ApproxInputTokens int
}

// UsageSnapshot normalizes token accounting across upstream dialects.
type UsageSnapshot struct {
	InputTokens        int
	OutputTokens       int
	CacheReadTokens    int
	CacheCreationToken int
	CacheUnknown       bool
	ThoughtTokens      int
	StopReason         string
	ResponseID         string
}

func resolveMaxOutputTokens(req *GeminiRequest, opts TranslateOptions) int {
	maxOut := opts.Model.DefaultMaxOut
	if maxOut <= 0 {
		maxOut = 16384
	}
	if req != nil && req.GenerationConfig != nil && req.GenerationConfig.MaxOutputTokens > 0 {
		maxOut = req.GenerationConfig.MaxOutputTokens
	}
	// An oversized parent-requested cap (an orchestrator asking for 65536 from
	// an executor with a smaller output limit) must clamp down.
	if opts.Model.MaxTokens > 0 && maxOut > opts.Model.MaxTokens {
		maxOut = opts.Model.MaxTokens
	}
	if opts.Model.ContextWindow > 0 && opts.ApproxInputTokens > 0 {
		// Small safety buffer for tokenizer error, never collapsing the output
		// budget below a usable floor.
		margin := min(2048, max(256, opts.ApproxInputTokens/20))
		headroom := opts.Model.ContextWindow - opts.ApproxInputTokens - margin
		if floor := min(1024, maxOut); headroom < floor {
			headroom = floor
		}
		if maxOut > headroom {
			maxOut = headroom
		}
	}
	return maxOut
}

func thinkingOff(effort string) bool {
	effort = strings.ToLower(strings.TrimSpace(effort))
	return effort == "off" || effort == "none"
}

func normalizeRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "model", "assistant":
		return "assistant"
	default:
		return "user"
	}
}

func deterministicToolID(msgIdx, partIdx, seq int, name string) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%d:%d:%d:%s", msgIdx, partIdx, seq, name)))
	return "toolu_" + hex.EncodeToString(h[:8])
}

func serializeToolResponse(resp map[string]any) string {
	if resp == nil {
		return "{}"
	}
	if s, ok := resp["output"].(string); ok && len(resp) == 1 {
		return s
	}
	if s, ok := resp["result"].(string); ok && len(resp) == 1 {
		return s
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return fmt.Sprintf("%v", resp)
	}
	return string(b)
}

// normalizeJSONSchema converts Gemini uppercase schema types (OBJECT, STRING, …)
// and string-encoded integer keywords recursively to standard JSON Schema.
func normalizeJSONSchema(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		if k == "$schema" {
			continue
		}
		if k == "type" {
			if s, ok := v.(string); ok {
				out[k] = strings.ToLower(s)
				continue
			}
		}
		if isSchemaIntKeyword(k) {
			if s, ok := v.(string); ok {
				if n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
					out[k] = n
					continue
				}
			}
		}
		switch typed := v.(type) {
		case map[string]any:
			out[k] = normalizeJSONSchema(typed)
		case []any:
			arr := make([]any, len(typed))
			for i, elem := range typed {
				if m, ok := elem.(map[string]any); ok {
					arr[i] = normalizeJSONSchema(m)
				} else {
					arr[i] = elem
				}
			}
			out[k] = arr
		default:
			out[k] = v
		}
	}
	if t, _ := out["type"].(string); t == "object" {
		if _, hasProps := out["properties"]; !hasProps {
			out["properties"] = map[string]any{}
		}
	}
	return out
}

func isSchemaIntKeyword(key string) bool {
	switch key {
	case "minItems", "maxItems", "minLength", "maxLength", "minProperties", "maxProperties":
		return true
	default:
		return false
	}
}

func isMimePrefix(mime, prefix string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(mime)), prefix)
}

// toGeminiUsage renders a UsageSnapshot on the Gemini wire.
func toGeminiUsage(u UsageSnapshot) *GeminiUsageMetadata {
	promptTotal := u.InputTokens + u.CacheCreationToken + u.CacheReadTokens
	return &GeminiUsageMetadata{
		PromptTokenCount:        promptTotal,
		CandidatesTokenCount:    u.OutputTokens,
		TotalTokenCount:         promptTotal + u.OutputTokens,
		CachedContentTokenCount: u.CacheReadTokens,
		ThoughtsTokenCount:      u.ThoughtTokens,
	}
}

func mapStopReason(reason string) string {
	switch reason {
	case "max_tokens":
		return "MAX_TOKENS"
	default:
		return "STOP"
	}
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	cut := s[:maxLen]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

// replayCacheFromExtras picks the first *ReplayCache from optional trailing
// translator arguments.
func replayCacheFromExtras(extras []any) *ReplayCache {
	for _, e := range extras {
		if c, ok := e.(*ReplayCache); ok && c != nil {
			return c
		}
	}
	return nil
}

// toolContextsFromExtras collects *ToolResponseContext values from optional
// trailing translator arguments.
func toolContextsFromExtras(extras []any) []*ToolResponseContext {
	var out []*ToolResponseContext
	for _, e := range extras {
		if c, ok := e.(*ToolResponseContext); ok && c != nil {
			out = append(out, c)
		}
	}
	return out
}

func decodeToolArgs(raw string) map[string]any {
	args := map[string]any{}
	if raw = strings.TrimSpace(raw); raw != "" {
		_ = json.Unmarshal([]byte(raw), &args)
	}
	if args == nil {
		args = map[string]any{}
	}
	return args
}
