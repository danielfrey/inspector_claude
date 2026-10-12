package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inspector_claude/internal/session"
)

// blocks marshals content blocks into a message, as the transcript stores them.
func blocks(role string, bs ...session.Block) *session.Message {
	raw, err := json.Marshal(bs)
	if err != nil {
		panic(err)
	}
	return &session.Message{Role: role, Content: raw}
}

func text(s string) session.Block { return session.Block{Type: "text", Text: s} }

// --- user turns nobody typed ------------------------------------------------

func TestUserKindClassification(t *testing.T) {
	cases := []struct {
		name string
		e    session.Entry
		want session.UserKind
	}{
		{"typed", session.Entry{Type: "user", PromptSource: "typed",
			Origin: &session.EntryOrigin{Kind: "human"}}, session.UserTyped},
		{"legacy transcript without markers", session.Entry{Type: "user"}, session.UserTyped},
		{"task notification", session.Entry{Type: "user", PromptSource: "system",
			Origin: &session.EntryOrigin{Kind: "task-notification"}}, session.UserTask},
		{"compact summary", session.Entry{Type: "user", IsCompactSummary: true}, session.UserCompact},
		{"other system turn", session.Entry{Type: "user", PromptSource: "system"}, session.UserSystem},
	}
	for _, c := range cases {
		if got := c.e.UserKind(); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// metaEntries is a conversation in which two of the three "user" turns were
// written by the machine — the shape that made the viewer show English text
// where the person had only ever typed German.
func metaEntries() []session.Entry {
	return []session.Entry{
		{Type: "user", PromptSource: "typed", Origin: &session.EntryOrigin{Kind: "human"},
			Message: blocks("user", text("Wie geht das?"))},
		{Type: "assistant", Message: blocks("assistant", text("So geht das."))},
		{Type: "user", PromptSource: "system", Origin: &session.EntryOrigin{Kind: "task-notification"},
			Message: blocks("user", text("<task-notification>Agent finished</task-notification>"))},
		{Type: "assistant", Message: blocks("assistant", text("Der Agent ist durch."))},
		{Type: "user", IsCompactSummary: true,
			Message: blocks("user", text("This session is being continued from a previous conversation."))},
	}
}

func TestMachineTurnsAreNotAttributedToTheUser(t *testing.T) {
	lines := renderEntries(metaEntries())

	var youHeaders int
	for _, l := range lines {
		if l.Kind == kHeaderYou {
			youHeaders++
		}
		if l.Kind == kText && strings.Contains(l.Text, "task-notification") {
			t.Errorf("machine text tagged as conversation: %q", l.Text)
		}
	}
	if youHeaders != 1 {
		t.Fatalf("expected exactly 1 typed question, got %d YOU headers", youHeaders)
	}

	conv := strings.Join(lineTexts(lines, true), "\n")
	for _, s := range []string{"task-notification", "This session is being continued"} {
		if strings.Contains(conv, s) {
			t.Errorf("conversation view still contains machine text %q", s)
		}
	}
	if !strings.Contains(conv, "Wie geht das?") {
		t.Error("conversation view lost the real question")
	}
	// The material is folded away, not dropped: it is still there at full detail.
	full := strings.Join(lineTexts(lines, false), "\n")
	if !strings.Contains(full, "This session is being continued") {
		t.Error("full view must still show the compaction summary")
	}
}

func TestMachineTurnsStayOutOfIndexes(t *testing.T) {
	entries := metaEntries()

	if n := len(pdfTOCEntries(entries)); n != 3 {
		// 1 question + 2 answers; neither machine turn is a question.
		t.Fatalf("pdf TOC: got %d entries, want 3", n)
	}
	for _, e := range pdfTOCEntries(entries) {
		if strings.Contains(e.Label, "task-notification") || strings.Contains(e.Label, "continued from") {
			t.Errorf("machine text in pdf TOC: %q", e.Label)
		}
	}
	html := renderSessionHTML(pdfTestSession(), entries)
	if strings.Contains(html, "toc-text\">&lt;task-notification") {
		t.Error("machine text in html TOC")
	}
	if !strings.Contains(html, "This session is being continued") {
		t.Error("html must still carry the compaction summary in a technical block")
	}
}

// --- subagent transcripts ---------------------------------------------------

// writeTranscript lays out a session file plus its subagents/ directory the way
// Claude Code does, and returns the path of the main transcript.
func writeTranscript(t *testing.T, id string, main []map[string]any, agents map[string][]map[string]any, meta map[string]map[string]any) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, id+".jsonl")
	writeJSONL(t, path, main)
	if len(agents) == 0 {
		return path
	}
	sub := filepath.Join(dir, id, "subagents")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	for name, lines := range agents {
		writeJSONL(t, filepath.Join(sub, name+".jsonl"), lines)
		raw, err := json.Marshal(meta[name])
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, name+".meta.json"), raw, 0644); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func writeJSONL(t *testing.T, path string, lines []map[string]any) {
	t.Helper()
	var b strings.Builder
	for _, l := range lines {
		raw, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestSubagentTranscriptIsSplicedIn(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	main := []map[string]any{
		{"type": "user", "sessionId": id, "promptSource": "typed",
			"message": map[string]any{"role": "user", "content": "Analysiere das."}},
		{"type": "assistant", "sessionId": id, "message": map[string]any{"role": "assistant",
			"content": []any{map[string]any{"type": "tool_use", "id": "toolu_1", "name": "Agent",
				"input": map[string]any{"description": "Explore the code"}}}}},
		{"type": "assistant", "sessionId": id, "message": map[string]any{"role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": "Der Agent ist fertig."}}}},
	}
	agent := []map[string]any{
		{"type": "user", "message": map[string]any{"role": "user", "content": "AGENT-PROMPT"}},
		{"type": "assistant", "message": map[string]any{"role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": "AGENT-BEFUND"}}}},
	}
	path := writeTranscript(t, id,
		main,
		map[string][]map[string]any{"agent-abc": agent},
		map[string]map[string]any{"agent-abc": {"agentType": "Explore", "description": "Explore the code", "toolUseId": "toolu_1"}},
	)

	entries, err := session.ReadEntries(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 5 {
		t.Fatalf("got %d entries, want 5 (3 main + 2 agent)", len(entries))
	}
	// The agent's run sits directly after the tool_use that spawned it.
	if entries[2].AgentDepth != 1 || entries[3].AgentDepth != 1 {
		t.Fatalf("agent entries not tagged: depths %d, %d", entries[2].AgentDepth, entries[3].AgentDepth)
	}
	if entries[4].AgentDepth != 0 {
		t.Fatal("the main conversation must resume at depth 0")
	}
	if !strings.Contains(entries[2].AgentLabel, "Explore") {
		t.Errorf("agent label = %q, want it to name the agent", entries[2].AgentLabel)
	}

	full := strings.Join(lineTexts(renderEntries(entries), false), "\n")
	for _, want := range []string{"AGENT-PROMPT", "AGENT-BEFUND", "agent · Explore · Explore the code"} {
		if !strings.Contains(full, want) {
			t.Errorf("full view is missing %q", want)
		}
	}
	// An agent's run is supporting material, not conversation.
	conv := strings.Join(lineTexts(renderEntries(entries), true), "\n")
	if strings.Contains(conv, "AGENT-BEFUND") {
		t.Error("agent transcript leaked into the conversation view")
	}
	if !strings.Contains(conv, "Der Agent ist fertig.") {
		t.Error("conversation view lost the main answer")
	}
}

func TestAgentRunRenderedAloneIsStillTheAgents(t *testing.T) {
	// What the browser and PDF views do: hand one agent's run to the renderer
	// on its own, to fold into a block. Its prompts are the agent's, so they
	// must not come back wearing the person's "YOU" header.
	run := []session.Entry{
		{AgentDepth: 1, AgentLabel: "Explore · Explore Vertragsvorlage placeholders",
			Type: "user", Message: blocks("user", text("AGENT-PROMPT"))},
		{AgentDepth: 1, AgentLabel: "Explore · Explore Vertragsvorlage placeholders",
			Type: "assistant", Message: blocks("assistant", text("AGENT-BEFUND"))},
	}
	lines := renderEntries(run)
	for _, l := range lines {
		if l.Kind == kHeaderYou || strings.Contains(l.Text, "▶ YOU") {
			t.Fatalf("agent prompt attributed to the user: %q", l.Text)
		}
		if l.Kind != kAgent {
			t.Errorf("line %q is tagged %v, want kAgent", l.Text, l.Kind)
		}
	}
	out := strings.Join(lineTexts(lines, false), "\n")
	if !strings.Contains(out, "▶ prompt") || !strings.Contains(out, "AGENT-PROMPT") {
		t.Errorf("agent prompt missing from %q", out)
	}
	// The enclosing block already names the agent, so the run adds no heading
	// and no indent of its own.
	if strings.Contains(out, "╭─ agent") {
		t.Error("a run rendered on its own must not repeat the agent heading")
	}
	if strings.HasPrefix(out, " ") {
		t.Error("a run rendered on its own must not be indented")
	}
	// Reached through a whole session, the same run does get both.
	full := strings.Join(lineTexts(renderEntries(append([]session.Entry{
		{Type: "user", Message: blocks("user", text("Frage"))},
	}, run...)), false), "\n")
	if !strings.Contains(full, "  ╭─ agent · Explore · Explore Vertragsvorlage placeholders") {
		t.Errorf("in-session rendering lost the agent boundary:\n%s", full)
	}
}

func TestOrphanedSubagentIsStillShown(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	main := []map[string]any{
		{"type": "user", "sessionId": id, "message": map[string]any{"role": "user", "content": "Frage"}},
	}
	agent := []map[string]any{
		{"type": "assistant", "message": map[string]any{"role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": "VERWAISTER-BEFUND"}}}},
	}
	// toolUseId points at a tool_use the main transcript does not contain.
	path := writeTranscript(t, id, main,
		map[string][]map[string]any{"agent-xyz": agent},
		map[string]map[string]any{"agent-xyz": {"agentType": "Plan", "toolUseId": "toolu_missing"}},
	)

	entries, err := session.ReadEntries(path)
	if err != nil {
		t.Fatal(err)
	}
	full := strings.Join(lineTexts(renderEntries(entries), false), "\n")
	if !strings.Contains(full, "VERWAISTER-BEFUND") {
		t.Error("an agent whose spawning tool call is gone must not vanish silently")
	}
}

func TestTranscriptWithoutSubagentsIsUnchanged(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	main := []map[string]any{
		{"type": "user", "sessionId": id, "message": map[string]any{"role": "user", "content": "Frage"}},
		{"type": "assistant", "sessionId": id, "message": map[string]any{"role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": "Antwort"}}}},
	}
	path := writeTranscript(t, id, main, nil, nil)
	entries, err := session.ReadEntries(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	for _, e := range entries {
		if e.AgentDepth != 0 {
			t.Error("no entry may be tagged as agent material")
		}
	}
}

// --- rune-safe clipping -----------------------------------------------------

func TestTruncateCutsOnRuneBoundary(t *testing.T) {
	// Every rune here is multi-byte, so a byte-wise cut lands inside one.
	s := strings.Repeat("ü", 50)
	got := truncate(s, 10)
	if !strings.HasPrefix(got, strings.Repeat("ü", 10)) {
		t.Fatalf("got %q, want it to start with 10 ü", got)
	}
	if !utf8Valid(got) {
		t.Fatalf("truncate produced invalid UTF-8: %q", got)
	}
	if !strings.Contains(got, "(+40 chars)") {
		t.Errorf("got %q, want the remainder counted in characters", got)
	}
	if truncate("kurz", 10) != "kurz" {
		t.Error("short strings must pass through untouched")
	}
}

func utf8Valid(s string) bool {
	for _, r := range s {
		if r == '�' {
			return false
		}
	}
	return true
}
