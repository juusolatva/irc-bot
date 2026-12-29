package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const withChat = minimal + `
[[llm.backend]]
base_url = "http://llm.example.test:11434/v1/"
model = "gemma"

[chat]
enabled = true
wake_words = ["kahvi"]
`

func TestChatDefaultsOff(t *testing.T) {
	cfg, _, err := Load(writeConfig(t, minimal, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Chat.Enabled || len(cfg.LLM.Backends) != 0 {
		t.Errorf("chat should be off without configuration: %+v", cfg.Chat)
	}
}

func TestChatLoad(t *testing.T) {
	t.Setenv(EnvLLMAPIKey, "from-env")
	content := strings.Replace(withChat, "http://", "https://", 1)
	cfg, _, err := Load(writeConfig(t, content, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	b := cfg.LLM.Backends[0]
	if b.BaseURL != "https://llm.example.test:11434/v1" {
		t.Errorf("trailing slash not trimmed: %q", b.BaseURL)
	}
	if b.Name != "llm.example.test:11434" {
		t.Errorf("default name = %q, want host", b.Name)
	}
	if b.APIKey != "from-env" {
		t.Errorf("api key from env not applied: %q", b.APIKey)
	}
	if cfg.Chat.ReplyChance != 0.03 || cfg.Chat.Persona != "" {
		t.Errorf("chat defaults: %+v", cfg.Chat)
	}
}

func TestPersonaFile(t *testing.T) {
	path := writeConfig(t, withChat+"persona_file = \"persona.txt\"\n", 0o600)
	persona := filepath.Join(filepath.Dir(path), "persona.txt")

	if _, _, err := Load(path); err == nil || !strings.Contains(err.Error(), "persona_file") {
		t.Errorf("missing persona file: err = %v", err)
	}

	os.WriteFile(persona, []byte("  Olet merirosvo.\n"), 0o600)
	cfg, _, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Chat.Persona != "Olet merirosvo." {
		t.Errorf("persona = %q", cfg.Chat.Persona)
	}

	os.WriteFile(persona, []byte(" \n"), 0o600)
	if _, _, err := Load(path); err == nil {
		t.Error("empty persona file accepted")
	}

	os.WriteFile(persona, []byte(strings.Repeat("a", maxPromptTextBytes+1)), 0o600)
	if _, _, err := Load(path); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("oversized persona file: err = %v", err)
	}
}

func TestInlinePersonaAndInstructions(t *testing.T) {
	cfg, _, err := Load(writeConfig(t, withChat+`persona = """
  Olet merirosvo.
"""
instructions = " Älä kysele jatkuvasti. "
`, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Chat.Persona != "Olet merirosvo." || cfg.Chat.Instructions != "Älä kysele jatkuvasti." {
		t.Errorf("persona = %q, instructions = %q", cfg.Chat.Persona, cfg.Chat.Instructions)
	}

	path := writeConfig(t, withChat+"persona = \"Olet merirosvo.\"\npersona_file = \"persona.txt\"\n", 0o600)
	os.WriteFile(filepath.Join(filepath.Dir(path), "persona.txt"), []byte("Olet kokki."), 0o600)
	if _, _, err := Load(path); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Errorf("persona and persona_file both set: err = %v", err)
	}
}

// The nick must not reach the model through the persona or instructions.
// Nicks too short to tell from ordinary words are not checked.
func TestPromptTextWithoutNick(t *testing.T) {
	blocked := map[string]func(*Config){
		"nick in persona":          func(c *Config) { c.Chat.Persona = "Nimesi on TestBot." },
		"nick in instructions":     func(c *Config) { c.Chat.Instructions = "Jos joku sanoo testbot, vastaa." },
		"inflected nick":           func(c *Config) { c.Chat.Persona = "Olet testbotin kaveri." },
		"alt nick in instructions": func(c *Config) { c.Identity.AltNicks = []string{"merikarhu"}; c.Chat.Instructions = "Olet Merikarhu." },
		"persona too large":        func(c *Config) { c.Chat.Persona = strings.Repeat("a", maxPromptTextBytes+1) },
	}
	allowed := map[string]func(*Config){
		"unrelated text":    func(c *Config) { c.Chat.Persona = "Olet merirosvo."; c.Chat.Instructions = "Älä kysele." },
		"short nick":        func(c *Config) { c.Identity.AltNicks = []string{"ol"}; c.Chat.Persona = "Olet merirosvo." },
		"part of the nick":  func(c *Config) { c.Chat.Persona = "Testaat mielelläsi uusia juttuja." },
		"no text, any nick": func(c *Config) {},
	}
	for name, mutate := range blocked {
		t.Run(name, func(t *testing.T) {
			cfg, _, err := Load(writeConfig(t, withChat, 0o600))
			if err != nil {
				t.Fatal(err)
			}
			mutate(cfg)
			if err := cfg.Validate(); err == nil {
				t.Error("Validate() succeeded, want error")
			}
		})
	}
	for name, mutate := range allowed {
		t.Run(name, func(t *testing.T) {
			cfg, _, err := Load(writeConfig(t, withChat, 0o600))
			if err != nil {
				t.Fatal(err)
			}
			mutate(cfg)
			if err := cfg.Validate(); err != nil {
				t.Errorf("Validate() = %v", err)
			}
		})
	}
}

func TestChatValidate(t *testing.T) {
	tests := map[string]func(*Config){
		"enabled without backend": func(c *Config) { c.LLM.Backends = nil },
		"bad url":                 func(c *Config) { c.LLM.Backends[0].BaseURL = "localhost:11434" },
		"ftp url":                 func(c *Config) { c.LLM.Backends[0].BaseURL = "ftp://x/v1" },
		"no model":                func(c *Config) { c.LLM.Backends[0].Model = "" },
		"chance above 1":          func(c *Config) { c.Chat.ReplyChance = 1.5 },
		"negative chance":         func(c *Config) { c.Chat.WakeWordChance = -0.1 },
		"short wake word":         func(c *Config) { c.Chat.WakeWords = []string{"k"} },
		"wake word in nick":       func(c *Config) { c.Identity.Nick = "Kahvibot" },
		"nick in wake word":       func(c *Config) { c.Identity.Nick = "kah"; c.Chat.WakeWords = []string{"hei kahvi"} },
		"wake word in alt nick":   func(c *Config) { c.Identity.AltNicks = []string{"xkahvix"} },
		"delays reversed":         func(c *Config) { c.Chat.MinDelay, c.Chat.MaxDelay = 10, 5 },
		"zero typing speed":       func(c *Config) { c.Chat.TypingSpeed = 0 },
		"zero per hour":           func(c *Config) { c.Chat.MaxRepliesPerHour = 0 },
		"tiny max tokens":         func(c *Config) { c.LLM.MaxTokens = 5 },
		"zero timeout":            func(c *Config) { c.LLM.Timeout = 0 },
		"effort with space":       func(c *Config) { c.LLM.Backends[0].ReasoningEffort = "very low" },
		"no history":              func(c *Config) { c.Chat.HistoryLines = 0 },
		"tiny reply limit":        func(c *Config) { c.Chat.MaxReplyChars = 19 },
		"temperature":             func(c *Config) { c.LLM.Temperature = 3 },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			cfg, _, err := Load(writeConfig(t, withChat, 0o600))
			if err != nil {
				t.Fatal(err)
			}
			mutate(cfg)
			if err := cfg.Validate(); err == nil {
				t.Error("Validate() succeeded, want error")
			}
		})
	}
}
