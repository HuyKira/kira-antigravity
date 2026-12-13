package config

// PresetDefinition describes a provider without containing credentials.
type PresetDefinition struct {
	ID                string        `json:"id"`
	Name              string        `json:"name"`
	API               string        `json:"api"`
	AuthType          string        `json:"auth"`
	BaseURL           string        `json:"baseUrl"`
	RequiresAccountID bool          `json:"requiresAccountId,omitempty"`
	DefaultModels     []ModelConfig `json:"defaultModels,omitempty"`
}

// ProviderPresets exposes only the built-in Kira AI provider. This plugin no
// longer ships third-party presets: every model comes from Kira's own catalog.
func ProviderPresets() map[string]PresetDefinition {
	return map[string]PresetDefinition{
		"kira": {
			ID:       DefaultKiraProviderID,
			Name:     "Kira AI",
			API:      "openai-compatible",
			AuthType: "bearer",
			BaseURL:  DefaultKiraBaseURL,
		},
	}
}
