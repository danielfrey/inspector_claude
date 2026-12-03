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

// Claude Code 2.1.33x logs every API request into the transcript as
// type=="api-request-blob" lines that carry a message (system prompt, tool
// definitions, earlier turns). They are bookkeeping, not conversation: they
// must neither render as Claude turns, nor count, nor be searchable.
func TestRequestLogIsNotConversation(t *testing.T) {
	const id = "66666666-2222-3333-4444-555555555555"
	path := writeTranscript(t, id, []map[string]any{
		{"type": "user", "sessionId": id, "promptSource": "typed",
			"message": map[string]any{"role": "user", "content": "Frage"}},
		{"type": "api-request-blob", "sessionId": id, "hash": "abc",
			"message": map[string]any{"role": "system", "content": []any{
				map[string]any{"type": "text", "text": "You are Claude Code, SYSTEMPROMPT"}}}},
		{"type": "api-request-blob", "sessionId": id, "hash": "def",
			"message": map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "Frage"}}}},
		{"type": "assistant", "sessionId": id, "message": map[string]any{"role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": "Antwort"}}}},
	}, nil, nil)

	entries, err := session.ReadEntries(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lineTexts(renderEntries(entries), false) {
		if strings.Contains(l, "SYSTEMPROMPT") {
			t.Fatalf("request log rendered: %q", l)
		}
	}
	if html := renderSessionHTML(session.Session{ID: id}, entries); strings.Contains(html, "SYSTEMPROMPT") {
		t.Error("request log in the HTML view")
	}

	ss, err := session.Scan(filepath.Dir(filepath.Dir(path)))
	if err != nil || len(ss) != 1 {
		t.Fatalf("scan: %v, %d sessions", err, len(ss))
	}
	if ss[0].MsgCount != 2 {
		t.Errorf("MsgCount = %d, want 2", ss[0].MsgCount)
	}
	if ss[0].Matches("systemprompt") != 0 {
		t.Error("request log is searchable")
	}
}

// The context Claude Code injects (attachment lines) shows at the detailed
// level only: in full in the browser view, as one line in the terminal. The
// token counter and messages typed while Claude worked are not context, and
// none of it is searchable or counted.
func TestContextIsTechnicalAndNamed(t *testing.T) {
	const id = "77777777-2222-3333-4444-555555555555"
	att := func(kind, text string) map[string]any {
		return map[string]any{"type": "attachment", "sessionId": id,
			"attachment": map[string]any{"type": kind},
			"rendered":   []any{map[string]any{"content": "<system-reminder>\n" + text + "\n</system-reminder>"}}}
	}
	path := writeTranscript(t, id, []map[string]any{
		{"type": "user", "sessionId": id, "promptSource": "typed",
			"message": map[string]any{"role": "user", "content": "Frage"}},
		att("environment", "ENVTEXT working directory"),
		att("instructions", "CLAUDEMDTEXT"),
		att("total_tokens_reminder", "<total_tokens>TOKENTEXT</total_tokens>"),
		att("queued_command", "QUEUEDTEXT"),
		{"type": "assistant", "sessionId": id, "message": map[string]any{"role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": "Antwort"}}}},
		att("edited_text_file", "EDITTEXT"),
	}, nil, nil)
	entries, err := session.ReadEntries(path)
	if err != nil {
		t.Fatal(err)
	}

	html := renderSessionHTML(session.Session{ID: id}, entries)
	for _, want := range []string{
		`<details class="tech"><summary>⚙ context · environment, CLAUDE.md &amp; memory · `,
		"── environment ──\nENVTEXT working directory\n\n── CLAUDE.md &amp; memory ──\nCLAUDEMDTEXT</pre>",
		`<summary>⚙ context · file changed on disk · 8 B</summary>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("HTML lacks %q", want)
		}
	}
	body := html[strings.Index(html, "<main>"):]
	if strings.Index(body, "ENVTEXT") > strings.Index(body, "Antwort") || strings.Index(body, "EDITTEXT") < strings.Index(body, "Antwort") {
		t.Error("context blocks out of place")
	}
	for _, not := range []string{"TOKENTEXT", "QUEUEDTEXT", "system-reminder"} {
		if strings.Contains(html, not) {
			t.Errorf("HTML shows %s", not)
		}
	}

	lines := renderEntries(entries)
	var ctxLines []string
	for _, l := range lines {
		if strings.Contains(l.Text, "ENVTEXT") || strings.Contains(l.Text, "CLAUDEMDTEXT") {
			t.Errorf("terminal view prints the context text: %q", l.Text)
		}
		if strings.Contains(l.Text, "⚙ context") {
			if l.Kind != kMeta {
				t.Errorf("context line is not technical: %q", l.Text)
			}
			ctxLines = append(ctxLines, strings.TrimSpace(l.Text))
		}
	}
	if len(ctxLines) != 2 || ctxLines[0] != "⚙ context · environment, CLAUDE.md & memory · 37 B" {
		t.Errorf("context lines: %q", ctxLines)
	}
	for _, l := range lineTexts(lines, true) {
		if strings.Contains(l, "context") {
			t.Errorf("conversation-only view shows %q", l)
		}
	}
	if _, err := renderSessionPDF(session.Session{ID: id}, entries, pdfTech); err != nil {
		t.Error(err)
	}

	ss, err := session.Scan(filepath.Dir(filepath.Dir(path)))
	if err != nil || len(ss) != 1 {
		t.Fatalf("scan: %v, %d sessions", err, len(ss))
	}
	if ss[0].MsgCount != 2 || ss[0].Matches("envtext") != 0 || ss[0].Matches("claudemdtext") != 0 {
		t.Errorf("context counted or searchable: %d msgs", ss[0].MsgCount)
	}
}

// Newer Claude Code versions deliver a message sent while Claude works as a
// queued_command attachment inside the running turn; background tasks and
// agents report back the same way. The person's message is theirs ("You",
// marked as sent meanwhile), the others are machine turns, and none of them
// ends Claude's turn: the narration before stays a step.
func TestQueuedMessages(t *testing.T) {
	const id = "88888888-2222-3333-4444-555555555555"
	queued := func(prompt string, a map[string]any) map[string]any {
		a["type"], a["prompt"] = "queued_command", prompt
		return map[string]any{"type": "attachment", "sessionId": id, "attachment": a,
			"rendered": []any{map[string]any{"content": "<system-reminder>\nThe user sent a new message while you were working:\n" + prompt + "\n</system-reminder>"}}}
	}
	path := writeTranscript(t, id, []map[string]any{
		{"type": "user", "sessionId": id, "promptSource": "typed",
			"message": map[string]any{"role": "user", "content": "Mach das Bild"}},
		{"type": "assistant", "sessionId": id, "message": map[string]any{"role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": "Ich zeichne es."}}}},
		queued("Der strich geht durch das Bild", map[string]any{"commandMode": "prompt", "origin": map[string]any{"kind": "human"}, "humanTurn": true}),
		queued("<task-notification>TASKDONE</task-notification>", map[string]any{"commandMode": "task-notification", "origin": map[string]any{"kind": "task-notification"}}),
		queued("<agent-message>PEERTEXT</agent-message>", map[string]any{"commandMode": "prompt", "origin": map[string]any{"kind": "peer"}, "isMeta": true}),
		{"type": "assistant", "sessionId": id, "message": map[string]any{"role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": "Fertig, ohne Strich."}}}},
		{"type": "user", "sessionId": id, "promptSource": "queued", "origin": map[string]any{"kind": "human"},
			"message": map[string]any{"role": "user", "content": "Danke (alte Form)"}},
	}, nil, nil)
	entries, err := session.ReadEntries(path)
	if err != nil {
		t.Fatal(err)
	}

	var heads []string
	for _, l := range renderEntries(entries) {
		if l.Kind == kHeaderYou || l.Kind == kMeta && strings.HasPrefix(l.Text, "⚑") || strings.HasPrefix(l.Text, "⚙ SYSTEM") {
			heads = append(heads, l.Text)
		}
		if strings.Contains(l.Text, "Ich zeichne es.") && !l.Step {
			t.Error("narration before a queued message became an answer")
		}
	}
	want := []string{"▶ YOU", "▶ YOU  · while Claude was working", metaHeader(session.UserTask), metaHeader(session.UserSystem), "▶ YOU  · while Claude was working"}
	if strings.Join(heads, "|") != strings.Join(want, "|") {
		t.Errorf("headers:\n got %q\nwant %q", heads, want)
	}

	html := renderSessionHTML(session.Session{ID: id}, entries)
	for _, w := range []string{
		`<div class="role">You<span class="role-note"> · while Claude was working</span></div>` + "\n<p>Der strich geht durch das Bild</p>",
		`toc-text">Der strich geht durch das Bild<`,
		`<section class="turn assistant step"><div class="role">Claude`,
	} {
		if !strings.Contains(html, w) {
			t.Errorf("HTML lacks %q", w)
		}
	}
	if strings.Count(html, `class="turn assistant answer"`) != 1 {
		t.Error("expected exactly one answer")
	}
	if strings.Contains(html, "toc-text\">&lt;task-notification") || strings.Contains(html, "toc-text\">&lt;agent-message") {
		t.Error("machine turn in the TOC")
	}
	if _, err := renderSessionPDF(session.Session{ID: id}, entries, pdfQA); err != nil {
		t.Error(err)
	}

	ss, err := session.Scan(filepath.Dir(filepath.Dir(path)))
	if err != nil || len(ss) != 1 {
		t.Fatalf("scan: %v, %d sessions", err, len(ss))
	}
	if ss[0].Matches("der strich geht") != 1 {
		t.Error("queued message not searchable")
	}
}
