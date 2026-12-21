package convert

import (
	"strings"
	"testing"
)

func skill(name string, disabled bool) map[string]any {
	return map[string]any{
		"name":                   name,
		"description":            name + " description",
		"filePath":               "/skills/" + name + "/SKILL.md",
		"baseDir":                "/skills/" + name,
		"disableModelInvocation": disabled,
	}
}

func TestSkillsBlockRendering(t *testing.T) {
	t.Run("keeps Pi's read-tool instruction and each skill's location", func(t *testing.T) {
		result := RenderSkillsBlock([]map[string]any{skill("browser", false)})
		if !strings.HasPrefix(result, "The following skills") || !strings.Contains(result, "Use the read tool to load") ||
			!strings.Contains(result, "<location>/skills/browser/SKILL.md</location>") {
			t.Fatalf("got %q", result)
		}
	})

	t.Run("emits nothing without visible skills", func(t *testing.T) {
		for name, skills := range map[string][]map[string]any{"no skills": nil, "only hidden one": {skill("hidden", true)}} {
			if got := RenderSkillsBlock(skills); got != "" {
				t.Errorf("%s: got %q", name, got)
			}
		}
	})

	t.Run("uses Pi's XML escaping", func(t *testing.T) {
		escaped := skill("browser", false)
		escaped["description"] = "read <this> & that"
		result := RenderSkillsBlock([]map[string]any{escaped})
		if !strings.Contains(result, "read &lt;this&gt; &amp; that") {
			t.Fatalf("got %q", result)
		}
	})

	t.Run("renders the exact block Pi's formatSkillsForPrompt produces", func(t *testing.T) {
		want := "The following skills provide specialized instructions for specific tasks.\n" +
			"Use the read tool to load a skill's file when the task matches its description.\n" +
			"When a skill file references a relative path, resolve it against the skill directory (parent of SKILL.md / dirname of the path) and use that absolute path in tool commands.\n" +
			"\n<available_skills>\n  <skill>\n    <name>a&quot;b</name>\n    <description>it&apos;s</description>\n    <location>/x</location>\n  </skill>\n</available_skills>"
		s := map[string]any{"name": `a"b`, "description": "it's", "filePath": "/x"}
		if got := RenderSkillsBlock([]map[string]any{s}); got != want {
			t.Fatalf("got %q", got)
		}
	})
}
