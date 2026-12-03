package main

import (
	"fmt"
	"strings"

	"inspector_claude/internal/session"
)

// The context Claude Code injects around a conversation — environment,
// CLAUDE.md and memory, tool, agent and skill listings, a file that changed
// on disk — is technical material: it shows only at the most detailed level.
// The browser view carries its full text in a collapsed block; the terminal
// and PDF views, which cannot fold, name it in one line, since at the start
// of a session it easily runs to 50 KB.

// contextLabels names the kinds that make up most context; any other kind
// is shown by its own name.
var contextLabels = map[string]string{
	"instructions":           "CLAUDE.md & memory",
	"session_context":        "session context",
	"deferred_tools_delta":   "tools",
	"agent_listing_delta":    "agents",
	"mcp_instructions_delta": "MCP instructions",
	"skill_listing":          "skills",
	"edited_text_file":       "file changed on disk",
}

func contextLabel(kind string) string {
	if l, ok := contextLabels[kind]; ok {
		return l
	}
	return strings.ReplaceAll(kind, "_", " ")
}

// contextKinds lists the kinds of a run of context, each once, in order.
func contextKinds(parts []session.ContextPart) string {
	var labels []string
	seen := map[string]bool{}
	for _, p := range parts {
		if l := contextLabel(p.Kind); !seen[l] {
			seen[l] = true
			labels = append(labels, l)
		}
	}
	return strings.Join(labels, ", ")
}

func contextSize(parts []session.ContextPart) string {
	n := 0
	for _, p := range parts {
		n += len(p.Text)
	}
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%d KB", (n+512)/1024)
}

// contextSummary is the one-line header of a run of context.
func contextSummary(parts []session.ContextPart) string {
	return "⚙ context · " + contextKinds(parts) + " · " + contextSize(parts)
}

// contextBody is the full text of a run, each kind under its own rule.
func contextBody(parts []session.ContextPart) string {
	var b strings.Builder
	prev := ""
	for i, p := range parts {
		if i > 0 {
			b.WriteString("\n\n")
		}
		if p.Kind != prev || i == 0 {
			b.WriteString("── " + contextLabel(p.Kind) + " ──\n")
			prev = p.Kind
		}
		b.WriteString(p.Text)
	}
	return b.String()
}
