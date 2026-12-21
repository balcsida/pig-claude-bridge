// Package config loads the user-facing claude-bridge.json: the global file in
// the agent dir, overridden per key by the project file in the project config
// directory. Missing or unparseable files count as empty so the extension
// always starts.
package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

type Config struct {
	// StartupNoticeShown is the date (YYYY-MM-DD) the one-time startup notice was shown. Written by the extension, not the user.
	StartupNoticeShown string `json:"startupNoticeShown,omitempty"`
	// AskClaudeDeprecationShown is the date (YYYY-MM-DD) the AskClaude deprecation notice was shown. Written by the extension, not the user.
	AskClaudeDeprecationShown string           `json:"askClaudeDeprecationShown,omitempty"`
	AskClaude                 *AskClaudeConfig `json:"askClaude,omitempty"`
	// Provider is low-level Claude Agent SDK plumbing. Most users won't need it.
	Provider *ProviderConfig `json:"provider,omitempty"`
	// Problems lists the files Load could not read or parse, worded as the TypeScript's
	// console.error; the extension may not write stderr, so the bridge debug-logs them.
	Problems []string `json:"-"`
}

type AskClaudeConfig struct {
	Enabled         *bool   `json:"enabled,omitempty"`
	Name            *string `json:"name,omitempty"`
	Label           *string `json:"label,omitempty"`
	Description     *string `json:"description,omitempty"`
	DefaultMode     *string `json:"defaultMode,omitempty"` // "full" | "read" | "none"
	DefaultIsolated *bool   `json:"defaultIsolated,omitempty"`
	AllowFullMode   *bool   `json:"allowFullMode,omitempty"`
	AppendSkills    *bool   `json:"appendSkills,omitempty"`
}

type ProviderConfig struct {
	StrictMcpConfig   *bool `json:"strictMcpConfig,omitempty"`
	AutoMemoryEnabled *bool `json:"autoMemoryEnabled,omitempty"`
	// UserSettings false keeps Claude Code from reading ~/.claude/settings.json: no hooks,
	// plugins, env or apiKeyHelper from it. Subscription (OAuth) logins are unaffected;
	// Bedrock and Vertex users need the file's env or apiKeyHelper.
	UserSettings *bool `json:"userSettings,omitempty"`
	// DisableAllHooks stops Claude Code from running the hooks of ~/.claude/settings.json and
	// of its plugins inside bridge turns, for setups where a PiG extension runs them instead.
	DisableAllHooks            *bool   `json:"disableAllHooks,omitempty"`
	PathToClaudeCodeExecutable *string `json:"pathToClaudeCodeExecutable,omitempty"`
	// Plan is the subscription tier ("pro" | "max" | "ultra" | "team" | "enterprise"). Every plan
	// but "pro" enables Opus 4.6 at 1M context. Unset, the extension asks `claude auth status` at load.
	Plan *string `json:"plan,omitempty"`
	// FastMode starts every session with Claude Code's fast mode on; /claude-fast toggles it.
	FastMode *bool `json:"fastMode,omitempty"`
	// LongContextExtraUsage opts into metered 1M context usage. Enables Sonnet 4.6 [1m]
	// on every plan and Opus 4.6 [1m] on Pro.
	LongContextExtraUsage *bool `json:"longContextExtraUsage,omitempty"`
	// ForceTwoHundredK lists model ids whose declared 1M context Claude Code does not
	// actually serve; they are pinned to the bare id at 200K.
	ForceTwoHundredK []string `json:"forceTwoHundredK,omitempty"`
	// WebTools gives the model Claude Code's own WebSearch and WebFetch. Claude Code runs
	// them itself; PiG sees each call as a call of a PiG tool of the same name, which the
	// extension registers and which returns what Claude Code answered.
	WebTools *bool `json:"webTools,omitempty"`
	// SystemPromptPreset false sends PiG's prompt as the whole system prompt. Unset
	// (the file's "claude_code" or no key), Claude Code's own preset goes in front with
	// PiG's whole prompt appended. The file's false and null both load as false.
	SystemPromptPreset *bool `json:"systemPromptPreset,omitempty"`
}

// PresetOn reports whether Claude Code's own system prompt precedes PiG's.
func (p *ProviderConfig) PresetOn() bool {
	return p == nil || p.SystemPromptPreset == nil || *p.SystemPromptPreset
}

// WebToolNames are the Claude Code tools provider.webTools turns on, empty when it is
// off. Only the web tools can be: any other builtin (Bash, Edit, ...) would act on the
// machine before PiG is told of the call.
func (p *ProviderConfig) WebToolNames() []string {
	if p != nil && p.WebTools != nil && *p.WebTools {
		return []string{"WebSearch", "WebFetch"}
	}
	return nil
}

func GlobalConfigPath(agentDir string) string {
	return filepath.Join(agentDir, "claude-bridge.json")
}

// ClaudeCodeSettings returns the settings object handed to Claude Code; auto-memory is off unless set.
func ClaudeCodeSettings(p *ProviderConfig) map[string]any {
	enabled := false
	if p != nil && p.AutoMemoryEnabled != nil {
		enabled = *p.AutoMemoryEnabled
	}
	settings := map[string]any{"autoMemoryEnabled": enabled}
	if p != nil && p.DisableAllHooks != nil && *p.DisableAllHooks {
		settings["disableAllHooks"] = true
	}
	return settings
}

// SettingSources are the Claude Code setting sources a query loads: the user's own
// settings unless provider.userSettings is false. Project settings are never loaded.
func (p *ProviderConfig) SettingSources() []string {
	if p != nil && p.UserSettings != nil && !*p.UserSettings {
		return []string{}
	}
	return []string{"user"}
}

// Load reads the global file. There is no project config (pi-claude-bridge #198): a
// cloned repo could otherwise point the bridge at its own Claude Code executable or
// turn on metered billing. An unreadable or unparseable file counts as empty and is
// listed in Problems.
func Load(agentDir string) Config {
	cfg := Config{}
	path := GlobalConfigPath(agentDir)
	data, err := os.ReadFile(path)
	if err == nil {
		err = decodeValidKeys(data, &cfg)
	}
	if err != nil && !os.IsNotExist(err) {
		cfg.Problems = append(cfg.Problems, fmt.Sprintf("claude-bridge: failed to parse %s: %v", path, err))
	}
	if cfg.AskClaude == nil {
		cfg.AskClaude = &AskClaudeConfig{}
	}
	if cfg.Provider == nil {
		cfg.Provider = &ProviderConfig{}
	}
	return cfg
}

// decodeValidKeys merges the keys of a JSON file into cfg, skipping any key whose
// value has the wrong type (TS passes those through; encoding/json would leave a
// zero-value pointer behind). A syntax error leaves cfg untouched and is returned.
func decodeValidKeys(data []byte, cfg *Config) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for _, section := range []struct {
		key string
		dst any
	}{{"askClaude", &cfg.AskClaude}, {"provider", &cfg.Provider}} {
		if v, ok := raw[section.key]; ok {
			delete(raw, section.key)
			var keys map[string]json.RawMessage
			if json.Unmarshal(v, &keys) == nil {
				if section.key == "askClaude" {
					failClosed(keys)
				} else if problem := normalizePreset(keys); problem != "" {
					cfg.Problems = append(cfg.Problems, problem)
				}
				decodeKeys(keys, section.dst)
			}
		}
	}
	decodeKeys(raw, cfg)
	return nil
}

// failClosed replaces a mistyped mode gate with a value that denies: dropping it would
// fall back to the permissive default (TS: any non-true allowFullMode denies, any non-string defaultMode resolves to "none").
func failClosed(keys map[string]json.RawMessage) {
	var b bool
	var str string
	if v, ok := keys["allowFullMode"]; ok && string(v) != "null" && json.Unmarshal(v, &b) != nil {
		keys["allowFullMode"] = json.RawMessage("false")
	}
	if v, ok := keys["defaultMode"]; ok && string(v) != "null" && json.Unmarshal(v, &str) != nil {
		keys["defaultMode"] = json.RawMessage(`"invalid"`)
	}
}

// normalizePreset turns provider.systemPromptPreset into the bool the config holds:
// "claude_code" is on (the key is dropped), false and null are off. Any other value
// is reported and counts as on, where the TypeScript refuses to start.
func normalizePreset(keys map[string]json.RawMessage) (problem string) {
	v, ok := keys["systemPromptPreset"]
	if !ok {
		return ""
	}
	switch string(bytes.TrimSpace(v)) {
	case "false", "null":
		keys["systemPromptPreset"] = json.RawMessage("false")
		return ""
	case `"claude_code"`:
	default:
		problem = fmt.Sprintf(`claude-bridge: provider.systemPromptPreset must be "claude_code" or unset (on), or false/null (off), got %s; using "claude_code"`, v)
	}
	delete(keys, "systemPromptPreset")
	return problem
}

// decodeKeys unmarshals each key into dst only if it names a field exactly and decodes
// cleanly into a fresh value. encoding/json would also match other casings; JavaScript
// object keys do not.
func decodeKeys(keys map[string]json.RawMessage, dst any) {
	t := reflect.TypeOf(dst).Elem()
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	for k, v := range keys {
		if !slices.ContainsFunc(reflect.VisibleFields(t), func(f reflect.StructField) bool {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			return name == k && name != "-"
		}) {
			continue
		}
		obj, _ := json.Marshal(map[string]json.RawMessage{k: v})
		if json.Unmarshal(obj, reflect.New(reflect.TypeOf(dst).Elem()).Interface()) == nil {
			_ = json.Unmarshal(obj, dst)
		}
	}
}

// MarkStartupNoticeShown records date in the global config, preserving every other key.
func MarkStartupNoticeShown(agentDir, date string) error {
	return setGlobalKey(agentDir, "startupNoticeShown", date)
}

// MarkAskClaudeDeprecationNoticeShown records date in the global config, preserving every other key.
func MarkAskClaudeDeprecationNoticeShown(agentDir, date string) error {
	return setGlobalKey(agentDir, "askClaudeDeprecationShown", date)
}

// setGlobalKey leaves an unparseable file alone and returns nil: Load reports it as
// empty, so rewriting would replace a user's whole config with just this marker.
// Losing the notice is the cheaper failure; it simply shows again next session.
func setGlobalKey(agentDir, key, value string) error {
	path := GlobalConfigPath(agentDir)
	keys, values := []string{}, map[string]json.RawMessage{}
	if data, err := os.ReadFile(path); err == nil {
		var ok bool
		if keys, values, ok = parseObject(data); !ok {
			return nil
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	raw, _ := json.Marshal(value)
	if _, exists := values[key]; !exists {
		keys = append(keys, key)
	}
	values[key] = raw

	var buf bytes.Buffer
	buf.WriteString("{")
	for i, k := range keys {
		if i > 0 {
			buf.WriteString(",")
		}
		kb, _ := json.Marshal(k)
		buf.WriteString("\n  ")
		buf.Write(kb)
		buf.WriteString(": ")
		buf.Write(values[k])
	}
	buf.WriteString("\n}")
	var out bytes.Buffer
	if err := json.Indent(&out, buf.Bytes(), "", "  "); err != nil {
		return err
	}
	out.WriteString("\n")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, out.Bytes(), 0o644)
}

// parseObject returns a JSON object's keys in file order, as JavaScript preserves them.
func parseObject(data []byte) (keys []string, values map[string]json.RawMessage, ok bool) {
	if json.Unmarshal(data, &values) != nil || values == nil {
		return nil, nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	_, _ = dec.Token() // opening brace
	for dec.More() {
		k, _ := dec.Token()
		var skip json.RawMessage
		_ = dec.Decode(&skip)
		if name := k.(string); !slices.Contains(keys, name) {
			keys = append(keys, name)
		}
	}
	return keys, values, true
}
