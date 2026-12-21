package convert

import "strings"

const (
	MCPServerName = "custom-tools"
	MCPToolPrefix = "mcp__" + MCPServerName + "__"
)

var xmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")

// RenderSkillsBlock renders the skills Pi would put in its prompt, for AskClaude,
// whose Claude Code reads a skill's file with its own Read tool. "" when no skill is visible.
func RenderSkillsBlock(skills []map[string]any) string {
	return strings.TrimSpace(formatSkillsForPrompt(skills))
}

// formatSkillsForPrompt is pi-coding-agent's formatSkillsForPrompt with the
// default "read" file reader (dist/core/skills.js).
func formatSkillsForPrompt(skills []map[string]any) string {
	var visible []map[string]any
	for _, s := range skills {
		if hidden, _ := s["disableModelInvocation"].(bool); !hidden {
			visible = append(visible, s)
		}
	}
	if len(visible) == 0 {
		return ""
	}
	lines := []string{
		"\n\nThe following skills provide specialized instructions for specific tasks.",
		"Use the read tool to load a skill's file when the task matches its description.",
		"When a skill file references a relative path, resolve it against the skill directory (parent of SKILL.md / dirname of the path) and use that absolute path in tool commands.",
		"",
		"<available_skills>",
	}
	for _, s := range visible {
		lines = append(lines,
			"  <skill>",
			"    <name>"+xmlEscaper.Replace(str(s["name"]))+"</name>",
			"    <description>"+xmlEscaper.Replace(str(s["description"]))+"</description>",
			"    <location>"+xmlEscaper.Replace(str(s["filePath"]))+"</location>",
			"  </skill>")
	}
	return strings.Join(append(lines, "</available_skills>"), "\n")
}
