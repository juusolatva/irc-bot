package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ircbot/internal/privacy"
)

func writeConfig(t *testing.T, content string, perm os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
	return path
}

const minimal = `
[server]
host = "irc.example.net"
[identity]
nick = "testbot"
[channel]
name = "!chan"
`

func TestLoadMinimalUsesDefaults(t *testing.T) {
	cfg, warnings, err := Load(writeConfig(t, minimal, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Errorf("unexpected warnings: %q", warnings)
	}
	if cfg.Server.Port != 6697 || !cfg.Server.TLS {
		t.Errorf("server defaults not applied: %+v", cfg.Server)
	}
	if !cfg.Bot.ListenOnly {
		t.Error("listen_only should default to true")
	}
	if cfg.Privacy.MemberNickPolicy != privacy.PolicyDrop {
		t.Errorf("policy = %q", cfg.Privacy.MemberNickPolicy)
	}
	if cfg.Identity.Username != "irc" {
		t.Errorf("username default = %q", cfg.Identity.Username)
	}
}

func TestExampleConfigIsValid(t *testing.T) {
	data, err := os.ReadFile("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := Load(writeConfig(t, string(data), 0o600))
	if err != nil {
		t.Fatalf("example config does not load: %v", err)
	}
	if cfg.Server.PingInterval != 2*time.Minute {
		t.Errorf("ping_interval = %v", cfg.Server.PingInterval)
	}
}

func TestLoadRejectsUnknownKeys(t *testing.T) {
	_, _, err := Load(writeConfig(t, minimal+"\n[bot]\nlisten_onyl = false\n", 0o600))
	if err == nil || !strings.Contains(err.Error(), "listen_onyl") {
		t.Errorf("err = %v, want unknown key error", err)
	}
}

func TestLoadEnvOverrides(t *testing.T) {
	t.Setenv(EnvServerPass, "from-env")
	t.Setenv(EnvChannelKey, "envkey")
	cfg, _, err := Load(writeConfig(t, minimal, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Password != "from-env" || cfg.Channel.Key != "envkey" {
		t.Errorf("env overrides not applied: %q %q", cfg.Server.Password, cfg.Channel.Key)
	}
}

func TestWarnsAboutReasoningOverride(t *testing.T) {
	content := minimal + `
[llm]
reasoning = true
[[llm.backend]]
name = "lmstudio"
base_url = "https://192.0.2.1:1234/v1"
model = "m"
reasoning_effort = "none"
[[llm.backend]]
name = "other"
base_url = "https://192.0.2.2:1234/v1"
model = "m"
reasoning_effort = "low"
`
	_, warnings, err := Load(writeConfig(t, content, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "(lmstudio)") {
		t.Errorf("warnings = %q", warnings)
	}
}

func TestWarnsAboutShortTerms(t *testing.T) {
	content := minimal + "\n[privacy]\nextra_terms = [\"Matti\", \"Xq\"]\n"
	_, warnings, err := Load(writeConfig(t, content, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "privacy.extra_terms") {
		t.Fatalf("warnings = %q, want one about extra_terms", warnings)
	}
	if strings.Contains(warnings[0], "Xq") {
		t.Errorf("the warning contains the protected term: %q", warnings[0])
	}
}

func TestWarnsAboutReadableSecrets(t *testing.T) {
	content := strings.Replace(minimal, `name = "!chan"`, "name = \"!chan\"\nkey = \"k\"", 1)
	_, warnings, err := Load(writeConfig(t, content, 0o644))
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "readable by other users") {
		t.Errorf("warnings = %q", warnings)
	}

	// Secrets from the environment only: nothing sensitive in the file.
	t.Setenv(EnvChannelKey, "k")
	if _, warnings, _ = Load(writeConfig(t, minimal, 0o644)); len(warnings) != 0 {
		t.Errorf("warnings = %q, want none", warnings)
	}
}

func TestValidate(t *testing.T) {
	tests := map[string]func(*Config){
		"missing host":     func(c *Config) { c.Server.Host = "" },
		"bad port":         func(c *Config) { c.Server.Port = 70000 },
		"nick with space":  func(c *Config) { c.Identity.Nick = "a b" },
		"nick digit":       func(c *Config) { c.Identity.Nick = "1abc" },
		"bad alt nick":     func(c *Config) { c.Identity.AltNicks = []string{"ok", "no!"} },
		"username space":   func(c *Config) { c.Identity.Username = "a b" },
		"realname crlf":    func(c *Config) { c.Identity.Realname = "x\r\nQUIT" },
		"channel prefix":   func(c *Config) { c.Channel.Name = "chan" },
		"channel comma":    func(c *Config) { c.Channel.Name = "#a,#b" },
		"key with space":   func(c *Config) { c.Channel.Key = "a b" },
		"policy":           func(c *Config) { c.Privacy.MemberNickPolicy = "maybe" },
		"max lines":        func(c *Config) { c.Bot.MaxLines = 0 },
		"quit crlf":        func(c *Config) { c.Bot.QuitMessage = "x\r\nNICK y" },
		"flood burst":      func(c *Config) { c.Flood.Burst = 0 },
		"no socket":        func(c *Config) { c.Control.Socket = "" },
		"log format":       func(c *Config) { c.Log.Format = "xml" },
		"log level":        func(c *Config) { c.Log.Level = "loud" },
		"reasoning tokens": func(c *Config) { c.LLM.ReasoningMaxTokens = c.LLM.MaxTokens - 1 },
		"no scripts":       func(c *Config) { c.Chat.AllowedScripts = nil },
		"unknown script":   func(c *Config) { c.Chat.AllowedScripts = []string{"Klingon"} },
		"sub-second ttl": func(c *Config) {
			c.LLM.Backends = []LLMBackend{{BaseURL: "http://192.0.2.1:1234/v1", Model: "m", TTL: 500 * time.Millisecond}}
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := Default()
			cfg.Server.Host = "irc.example.net"
			cfg.Identity.Nick = "testbot"
			cfg.Channel.Name = "#chan"
			if err := cfg.Validate(); err != nil {
				t.Fatalf("base config invalid: %v", err)
			}
			mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Error("Validate() succeeded, want error")
			}
		})
	}
}

func TestDefaultSocketPath(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1234")
	if got := DefaultSocketPath(); got != "/run/user/1234/ircbot/control.sock" {
		t.Errorf("got %q", got)
	}

	// Without a runtime directory, users must not share a socket path.
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("TMPDIR", "/tmp/x")
	if got, want := DefaultSocketPath(), fmt.Sprintf("/tmp/x/ircbot-%d/control.sock", os.Getuid()); got != want {
		t.Errorf("fallback = %q, want %q", got, want)
	}
}

func TestLoadErrors(t *testing.T) {
	if _, _, err := Load(filepath.Join(t.TempDir(), "missing.toml")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file: err = %v, want ErrNotExist", err)
	}
	_, _, err := Load(writeConfig(t, minimal+"[log]\nlevel = \"loud\"\n", 0o600))
	if err == nil || !strings.Contains(err.Error(), "log.level") {
		t.Errorf("invalid value: err = %v, want it to name log.level", err)
	}
}

func TestWarnsAboutWeakenedProtection(t *testing.T) {
	tests := map[string]struct{ from, to, want string }{
		"no TLS":        {"[identity]", "tls = false\n[identity]", "server.tls is off"},
		"no TLS verify": {"[identity]", "tls_verify = false\n[identity]", "server.tls_verify is off"},
		"nick policy":   {"[channel]", "[privacy]\nmember_nick_policy = \"off\"\n[channel]", "member_nick_policy is off"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, warnings, err := Load(writeConfig(t, strings.Replace(minimal, tt.from, tt.to, 1), 0o600))
			if err != nil {
				t.Fatal(err)
			}
			if len(warnings) != 1 || !strings.Contains(warnings[0], tt.want) {
				t.Errorf("warnings = %q, want one containing %q", warnings, tt.want)
			}
		})
	}
}
