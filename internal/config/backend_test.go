package config

import (
	"strings"
	"testing"
)

// An API key is never sent in clear text over the network, whether it is in
// the file or in the environment. Without a key, plain HTTP to another
// machine only gives a warning.
func TestPlainHTTPBackend(t *testing.T) {
	tests := []struct {
		url    string
		remote bool // plain HTTP to another machine
	}{
		{"http://llm.example.test:11434/v1", true},
		{"http://192.0.2.1:1234/v1", true},
		{"http://localhost.example.test/v1", true},
		{"http://127.0.0.1.example.test/v1", true},
		{"HTTP://192.0.2.1/v1", true},
		{"https://llm.example.test/v1", false},
		{"http://localhost:11434/v1", false},
		{"http://LOCALHOST:11434/v1", false},
		{"http://127.0.0.1:1234/v1", false},
		{"http://[::1]:1234/v1", false},
	}
	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			content := strings.Replace(withChat, "http://llm.example.test:11434/v1/", tt.url, 1)
			_, warnings, err := Load(writeConfig(t, content, 0o600))
			if err != nil {
				t.Fatalf("without a key: %v", err)
			}
			if warned := len(warnings) == 1 && strings.Contains(warnings[0], "plain HTTP"); warned != tt.remote {
				t.Errorf("warnings = %q, want one: %v", warnings, tt.remote)
			}

			withKey := strings.Replace(content, `model = "gemma"`, "model = \"gemma\"\napi_key = \"file-key\"", 1)
			checkKeyRefused(t, withKey, tt.remote)
			t.Setenv(EnvLLMAPIKey, "env-key")
			checkKeyRefused(t, content, tt.remote)
		})
	}
}

func checkKeyRefused(t *testing.T, content string, want bool) {
	t.Helper()
	_, _, err := Load(writeConfig(t, content, 0o600))
	if refused := err != nil && strings.Contains(err.Error(), "unencrypted"); refused != want {
		t.Errorf("with a key: err = %v, want refused: %v", err, want)
	}
	if err != nil && strings.Contains(err.Error(), "-key") {
		t.Errorf("the error contains the key: %v", err)
	}
}
