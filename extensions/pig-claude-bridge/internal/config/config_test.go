package config

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

var datePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func ptr[T any](v T) *T { return &v }

func TestClaudeCodeSettings(t *testing.T) {
	t.Run("disables auto-memory by default", func(t *testing.T) {
		want := map[string]any{"autoMemoryEnabled": false}
		if got := ClaudeCodeSettings(nil); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		if got := ClaudeCodeSettings(&ProviderConfig{}); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("allows auto-memory to be enabled", func(t *testing.T) {
		got := ClaudeCodeSettings(&ProviderConfig{AutoMemoryEnabled: ptr(true)})
		if want := map[string]any{"autoMemoryEnabled": true}; !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestLoad(t *testing.T) {
	t.Run("markStartupNoticeShown records today's date without dropping existing settings", func(t *testing.T) {
		agentDir := t.TempDir()
		path := GlobalConfigPath(agentDir)
		write(t, path, `{"askClaude":{"enabled":false},"provider":{"strictMcpConfig":false}}`)

		if err := MarkStartupNoticeShown(agentDir, "2026-10-25"); err != nil {
			t.Fatal(err)
		}
		want := "{\n  \"askClaude\": {\n    \"enabled\": false\n  },\n  \"provider\": {\n    \"strictMcpConfig\": false\n  },\n  \"startupNoticeShown\": \"2026-10-25\"\n}\n"
		if got := read(t, path); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		cfg := Load(agentDir)
		if cfg.StartupNoticeShown != "2026-10-25" || !datePattern.MatchString(cfg.StartupNoticeShown) {
			t.Fatalf("startupNoticeShown = %q", cfg.StartupNoticeShown)
		}
		if !reflect.DeepEqual(cfg.AskClaude, &AskClaudeConfig{Enabled: ptr(false)}) ||
			!reflect.DeepEqual(cfg.Provider, &ProviderConfig{StrictMcpConfig: ptr(false)}) {
			t.Fatalf("settings dropped: %+v", cfg)
		}
	})

	t.Run("markAskClaudeDeprecationNoticeShown records today's date without dropping settings", func(t *testing.T) {
		agentDir := t.TempDir()
		path := GlobalConfigPath(agentDir)
		write(t, path, `{"askClaude":{"enabled":true}}`)

		if err := MarkAskClaudeDeprecationNoticeShown(agentDir, "2026-10-25"); err != nil {
			t.Fatal(err)
		}
		want := "{\n  \"askClaude\": {\n    \"enabled\": true\n  },\n  \"askClaudeDeprecationShown\": \"2026-10-25\"\n}\n"
		if got := read(t, path); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("markStartupNoticeShown leaves an unparseable config untouched", func(t *testing.T) {
		agentDir := t.TempDir()
		path := GlobalConfigPath(agentDir)
		malformed := `{ "askClaude": { "enabled": true }, }`
		write(t, path, malformed)

		if err := MarkStartupNoticeShown(agentDir, "2026-10-25"); err != nil {
			t.Fatal(err)
		}
		if got := read(t, path); got != malformed {
			t.Fatalf("a typo must not cost the user their config: got %q", got)
		}
	})

	t.Run("markStartupNoticeShown creates the config when there is none", func(t *testing.T) {
		agentDir := t.TempDir()
		agentDir = filepath.Join(agentDir, "nested", "agent")
		if got := Load(agentDir).StartupNoticeShown; got != "" {
			t.Fatalf("got %q before marking", got)
		}
		if err := MarkStartupNoticeShown(agentDir, "2026-10-25"); err != nil {
			t.Fatal(err)
		}
		if got := Load(agentDir).StartupNoticeShown; got != "2026-10-25" {
			t.Fatalf("got %q after marking", got)
		}
	})

	t.Run("resolves global config via the agent dir, not hardcoded ~/.pi/agent", func(t *testing.T) {
		agentDir := t.TempDir()
		write(t, filepath.Join(agentDir, "claude-bridge.json"), `{"provider":{"plan":"max"}}`)

		want := Config{Provider: &ProviderConfig{Plan: ptr("max")}, AskClaude: &AskClaudeConfig{}}
		if got := Load(agentDir); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("invalid JSON counts as empty", func(t *testing.T) {
		agentDir := t.TempDir()
		write(t, GlobalConfigPath(agentDir), `{ "provider": { "plan": "pro" }, }`)

		got := Load(agentDir)
		if len(got.Problems) != 1 || !strings.HasPrefix(got.Problems[0], "claude-bridge: failed to parse "+GlobalConfigPath(agentDir)+": ") {
			t.Fatalf("problems = %q", got.Problems)
		}
		got.Problems = nil
		want := Config{Provider: &ProviderConfig{}, AskClaude: &AskClaudeConfig{}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("a project .pi/claude-bridge.json is not read (pi-claude-bridge #198)", func(t *testing.T) {
		agentDir := t.TempDir()
		write(t, filepath.Join(agentDir, "..", ".pi", "claude-bridge.json"), `{"provider":{"plan":"max"}}`)
		want := Config{Provider: &ProviderConfig{}, AskClaude: &AskClaudeConfig{}}
		if got := Load(agentDir); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("missing files are not problems", func(t *testing.T) {
		if got := Load(t.TempDir()).Problems; got != nil {
			t.Fatalf("problems = %q", got)
		}
	})

	t.Run("keys match exactly, not case-insensitively", func(t *testing.T) {
		agentDir := t.TempDir()
		write(t, GlobalConfigPath(agentDir), `{"Provider":{"plan":"max"},"provider":{"Plan":"max","strictMcpConfig":true},"askClaude":{"ENABLED":true},"StartupNoticeShown":"2026-10-25"}`)

		want := Config{Provider: &ProviderConfig{StrictMcpConfig: ptr(true)}, AskClaude: &AskClaudeConfig{}}
		if got := Load(agentDir); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("markStartupNoticeShown replaces an earlier date in place", func(t *testing.T) {
		agentDir := t.TempDir()
		path := GlobalConfigPath(agentDir)
		write(t, path, `{"startupNoticeShown":"2026-01-02","provider":{"plan":"max"}}`)

		if err := MarkStartupNoticeShown(agentDir, "2026-10-25"); err != nil {
			t.Fatal(err)
		}
		want := "{\n  \"startupNoticeShown\": \"2026-10-25\",\n  \"provider\": {\n    \"plan\": \"max\"\n  }\n}\n"
		if got := read(t, path); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("a mistyped value keeps the file's other keys", func(t *testing.T) {
		agentDir := t.TempDir()
		write(t, GlobalConfigPath(agentDir), `{"provider":{"plan":"max","forceTwoHundredK":"claude-x"},"askClaude":{"enabled":"false"}}`)

		want := Config{Provider: &ProviderConfig{Plan: ptr("max")}, AskClaude: &AskClaudeConfig{}}
		if got := Load(agentDir); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})
}

func TestLoadFailsClosedForMistypedModeGates(t *testing.T) {
	for _, c := range []struct {
		name, body string
		want       AskClaudeConfig
	}{
		{"a non-boolean allowFullMode (string) denies full mode", `{"askClaude":{"allowFullMode":"false"}}`, AskClaudeConfig{AllowFullMode: ptr(false)}},
		{"a non-boolean allowFullMode (number) denies full mode", `{"askClaude":{"allowFullMode":0}}`, AskClaudeConfig{AllowFullMode: ptr(false)}},
		{"a null allowFullMode stays unset", `{"askClaude":{"allowFullMode":null}}`, AskClaudeConfig{}},
		{"a non-string defaultMode becomes an unrecognised mode", `{"askClaude":{"defaultMode":5}}`, AskClaudeConfig{DefaultMode: ptr("invalid")}},
		{"a null defaultMode stays unset", `{"askClaude":{"defaultMode":null}}`, AskClaudeConfig{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			agentDir := t.TempDir()
			write(t, GlobalConfigPath(agentDir), c.body)
			if got := Load(agentDir).AskClaude; !reflect.DeepEqual(*got, c.want) {
				t.Fatalf("got %+v, want %+v", *got, c.want)
			}
		})
	}
}

func TestWebToolNamesAreOnlyTheWebToolsAndOnlyWhenAsked(t *testing.T) {
	var none *ProviderConfig
	for name, p := range map[string]*ProviderConfig{"nil": none, "unset": {}, "false": {WebTools: ptr(false)}} {
		if got := p.WebToolNames(); len(got) != 0 {
			t.Errorf("%s: WebToolNames() = %#v", name, got)
		}
	}
	agentDir := t.TempDir()
	write(t, GlobalConfigPath(agentDir), `{"provider":{"webTools":true}}`)
	if got := Load(agentDir).Provider.WebToolNames(); !reflect.DeepEqual(got, []string{"WebSearch", "WebFetch"}) {
		t.Fatalf("WebToolNames() = %v", got)
	}
	write(t, GlobalConfigPath(agentDir), `{"provider":{"webTools":"yes"}}`)
	if got := Load(agentDir).Provider.WebToolNames(); len(got) != 0 {
		t.Fatalf("a mistyped webTools turned tools on: %v", got)
	}
}

func TestSystemPromptPreset(t *testing.T) {
	for _, c := range []struct {
		provider string
		on       bool
		problem  bool
	}{
		{`{}`, true, false},
		{`{"systemPromptPreset":"claude_code"}`, true, false},
		{`{"systemPromptPreset":false}`, false, false},
		{`{"systemPromptPreset":null}`, false, false},
		// The TypeScript refuses to start on these; the port reports them and keeps the default.
		{`{"systemPromptPreset":true}`, true, true},
		{`{"systemPromptPreset":"other"}`, true, true},
	} {
		dir := t.TempDir()
		write(t, GlobalConfigPath(dir), `{"provider":`+c.provider+`}`)
		cfg := Load(dir)
		if got := cfg.Provider.PresetOn(); got != c.on {
			t.Errorf("%s: PresetOn = %t, want %t", c.provider, got, c.on)
		}
		if got := len(cfg.Problems) == 1 && strings.Contains(cfg.Problems[0], "systemPromptPreset must be"); got != c.problem {
			t.Errorf("%s: problems = %q", c.provider, cfg.Problems)
		}
	}
	if !(*ProviderConfig)(nil).PresetOn() {
		t.Error("no provider config must mean the preset is on")
	}
}

func TestHooksAndUserSettingsSwitches(t *testing.T) {
	if got := ClaudeCodeSettings(&ProviderConfig{DisableAllHooks: ptr(true)}); !reflect.DeepEqual(got, map[string]any{"autoMemoryEnabled": false, "disableAllHooks": true}) {
		t.Errorf("settings = %v", got)
	}
	if _, set := ClaudeCodeSettings(&ProviderConfig{DisableAllHooks: ptr(false)})["disableAllHooks"]; set {
		t.Error("disableAllHooks false must not reach Claude Code's settings")
	}
	for _, c := range []struct {
		p    *ProviderConfig
		want []string
	}{{nil, []string{"user"}}, {&ProviderConfig{}, []string{"user"}}, {&ProviderConfig{UserSettings: ptr(true)}, []string{"user"}}, {&ProviderConfig{UserSettings: ptr(false)}, []string{}}} {
		if got := c.p.SettingSources(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("SettingSources(%+v) = %v, want %v", c.p, got, c.want)
		}
	}
	dir := t.TempDir()
	write(t, GlobalConfigPath(dir), `{"provider":{"disableAllHooks":true,"userSettings":false}}`)
	if p := Load(dir).Provider; p.DisableAllHooks == nil || !*p.DisableAllHooks || len(p.SettingSources()) != 0 {
		t.Errorf("loaded = %+v", p)
	}
}
