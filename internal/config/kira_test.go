package config

import (
	"strings"
	"testing"
)

func TestNormalizeKiraIconURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"//kiraai.vn/images/logo.png", "https://kiraai.vn/images/logo.png"},
		{"/files/2026/10/claude.webp", "https://kiraai.vn/files/2026/10/claude.webp"},
		{"http://kiraai.vn/upload/model_icons/a.png", "https://kiraai.vn/upload/model_icons/a.png"},
		{"https://kiraai.vn/upload/model_icons/b.jpg", "https://kiraai.vn/upload/model_icons/b.jpg"},
		{"javascript:alert(1)", ""},
		{"data:image/png;base64,abc", ""},
		{"http://evil.example/x.png", ""},
		{"https://kiraai.vn/bad url.png", ""},
	}
	for _, tc := range cases {
		if got := NormalizeKiraIconURL(tc.in); got != tc.want {
			t.Errorf("NormalizeKiraIconURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSanitizeKiraIconSVG(t *testing.T) {
	valid := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M0 0h24v24H0z"/></svg>`
	if got := SanitizeKiraIconSVG("  " + valid + "\n"); got != valid {
		t.Fatalf("SanitizeKiraIconSVG(valid) = %q", got)
	}
	for _, bad := range []string{
		"",
		"not svg",
		`<svg><script>alert(1)</script></svg>`,
		`<svg><foreignObject><div>x</div></foreignObject></svg>`,
		`<svg><a href="javascript:alert(1)"></a></svg>`,
		`<svg>` + strings.Repeat("a", 33*1024) + `</svg>`,
	} {
		if got := SanitizeKiraIconSVG(bad); got != "" {
			t.Errorf("SanitizeKiraIconSVG(%q...) = %q, want empty", bad[:min(len(bad), 40)], got)
		}
	}
}

func TestKiraModelToModelConfigAndMergePreservesIcons(t *testing.T) {
	svg := `<svg viewBox="0 0 24 24"><path d="M1 1h22v22H1z"/></svg>`
	m := KiraModel{
		ID:          "glm-5.4",
		Name:        "GLM 5.4",
		Type:        "chat",
		Status:      "active",
		InputTypes:  []string{"text"},
		InputLimit:  128000,
		OutputLimit: 32768,
		IconSVG:     svg,
		IconURL:     "/files/2026/10/glm.webp",
	}
	cfg := m.ToModelConfig()
	if cfg.IconSVG != svg {
		t.Fatalf("IconSVG = %q, want %q", cfg.IconSVG, svg)
	}
	if cfg.IconURL != "https://kiraai.vn/files/2026/10/glm.webp" {
		t.Fatalf("IconURL = %q", cfg.IconURL)
	}
	if !cfg.Reasoning || cfg.Thinking.Mode != "enabled" || cfg.Thinking.DefaultLevel != "high" {
		t.Fatalf("expected thinking enabled by default with high, got reasoning=%v thinking=%+v", cfg.Reasoning, cfg.Thinking)
	}
	if got := strings.Join(cfg.Thinking.Efforts, ","); got != "low,medium,high,xhigh" {
		t.Fatalf("default efforts = %q, want low,medium,high,xhigh", got)
	}

	// Legacy entry without thinking config upgrades cleanly to default thinking on refresh.
	legacy := []ModelConfig{{ID: "glm-5.4", Enabled: false, ContextWindow: 128000, MaxTokens: 32768, DefaultMaxOut: 32768}}
	merged := MergeKiraModels([]ModelConfig{cfg}, legacy)
	if len(merged) != 1 || merged[0].Enabled {
		t.Fatalf("expected disabled flag preserved, got %+v", merged)
	}
	if merged[0].IconSVG != svg || merged[0].IconURL != "https://kiraai.vn/files/2026/10/glm.webp" {
		t.Fatalf("expected refreshed icons after merge, got %+v", merged[0])
	}
	if !merged[0].Reasoning || merged[0].Thinking.DefaultLevel != "high" {
		t.Fatalf("expected legacy entry to upgrade to default thinking, got %+v", merged[0])
	}

	// Explicit custom thinking (e.g. DeepSeek low/high/max or explicitly off) survives refresh.
	custom := []ModelConfig{{
		ID: "glm-5.4", Enabled: true, Reasoning: true,
		Thinking:      ThinkingConfig{Mode: "enabled", Efforts: []string{"low", "high", "max"}, DefaultLevel: "high"},
		ContextWindow: 128000, MaxTokens: 32768, DefaultMaxOut: 32768,
	}}
	mergedCustom := MergeKiraModels([]ModelConfig{cfg}, custom)
	if got := strings.Join(mergedCustom[0].Thinking.Efforts, ","); got != "low,high,max" {
		t.Fatalf("expected custom efforts preserved, got %q", got)
	}

	explicitOff := []ModelConfig{{
		ID: "glm-5.4", Enabled: true, Reasoning: false,
		Thinking:      ThinkingConfig{Mode: "off", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultLevel: "high"},
		ContextWindow: 128000, MaxTokens: 32768, DefaultMaxOut: 32768,
	}}
	mergedOff := MergeKiraModels([]ModelConfig{cfg}, explicitOff)
	if mergedOff[0].Reasoning || mergedOff[0].Thinking.Mode != "off" {
		t.Fatalf("expected explicitly disabled thinking preserved, got %+v", mergedOff[0])
	}
}
