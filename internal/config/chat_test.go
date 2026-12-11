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
	cfg, _, err := Load(writeConfig(t, withChat, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	b := cfg.LLM.Backends[0]
	if b.BaseURL != "http://llm.example.test:11434/v1" {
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
