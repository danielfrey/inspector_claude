// Package session reads Claude Code session transcripts (the JSONL files
// under ~/.claude/projects/<encoded-project>/<session-uuid>.jsonl).
//
// The on-disk format is NOT an officially documented/stable schema, so every
// struct here is deliberately tolerant: unknown fields are ignored, missing
// fields are zero, and a malformed line is skipped rather than fatal. A future
// format change should at worst degrade rendering, never crash the tool.
package session

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Entry is one line of a transcript. Many line types exist (mode,
// permission-mode, system, file-history-snapshot, attachment, summary, user,
// assistant, ...); we only lean on a handful of fields.
type Entry struct {
	Type        string   `json:"type"`
	SessionID   string   `json:"sessionId"`
	UUID        string   `json:"uuid"`
	Timestamp   string   `json:"timestamp"`
	CWD         string   `json:"cwd"`
	GitBranch   string   `json:"gitBranch"`
	Version     string   `json:"version"`
	Entrypoint  string   `json:"entrypoint"` // "cli" (Claude Code) or "sdk-ts" (SDK/ACP, e.g. Tidewave)
	IsSidechain bool     `json:"isSidechain"`
	Summary     string   `json:"summary"` // present on type=="summary" lines
	AITitle     string   `json:"aiTitle"` // present on type=="ai-title" lines
	Message     *Message `json:"message"`

	// Not every type=="user" line is something the person typed: background
	// tasks and agents post their results as user turns, and a compaction
	// injects its summary the same way. These markers tell them apart.
	IsCompactSummary bool         `json:"isCompactSummary"`
	PromptSource     string       `json:"promptSource"` // "typed" (human) or "system"
	Origin           *EntryOrigin `json:"origin"`

	// type=="attachment" lines record what Claude Code put into the model's
	// context besides the conversation — environment, CLAUDE.md and memory,
	// tool and skill listings, a file changed on disk — with Rendered holding
	// the text as the model received it. See Context.
	Attachment *EntryAttachment `json:"attachment"`
	Rendered   json.RawMessage  `json:"rendered"`

	// Set by ReadEntries on entries spliced in from a subagent transcript;
	// never present in the file itself. Depth 0 is the main conversation.
	AgentDepth int    `json:"-"`
	AgentLabel string `json:"-"`

	// MidTurn marks a user turn delivered while Claude was still working
	// (see decodeEntry): it does not end Claude's turn.
	MidTurn bool `json:"-"`
}

// EntryAttachment is the attachment of an attachment line: its kind and,
// for a queued_command, the message and where it came from.
type EntryAttachment struct {
	Type        string          `json:"type"`
	Prompt      json.RawMessage `json:"prompt"`
	CommandMode string          `json:"commandMode"` // "prompt" or "task-notification"
	Origin      *EntryOrigin    `json:"origin"`      // "human", "peer", "task-notification"
	IsMeta      bool            `json:"isMeta"`
}

// ContextPart is one piece of context Claude Code injected into a session.
type ContextPart struct {
	Kind string // attachment type: "environment", "instructions", "skill_listing", ...
	Text string // as the model received it, without the <system-reminder> wrapper
}

// notContext lists attachment kinds that carry text but are no context: the
// running token budget Claude Code appends to nearly every turn, and a
// message the person typed while Claude was still working.
var notContext = map[string]bool{
	"total_tokens_reminder": true,
	"queued_command":        true,
}

// Context returns the context this entry injected, or nil for an entry that
// is not an attachment or whose attachment holds no context text.
func (e Entry) Context() []ContextPart {
	if e.Type != "attachment" || e.Attachment == nil || len(e.Rendered) == 0 || notContext[e.Attachment.Type] {
		return nil
	}
	var texts []string
	var parts []struct {
		Content string `json:"content"`
	}
	if json.Unmarshal(e.Rendered, &parts) == nil {
		for _, p := range parts {
			texts = append(texts, p.Content)
		}
	} else {
		var s string
		if json.Unmarshal(e.Rendered, &s) == nil {
			texts = []string{s}
		}
	}
	var out []ContextPart
	for _, t := range texts {
		t = strings.TrimSpace(t)
		t = strings.TrimPrefix(t, "<system-reminder>")
		t = strings.TrimSuffix(t, "</system-reminder>")
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, ContextPart{Kind: e.Attachment.Type, Text: t})
		}
	}
	return out
}

// EntryOrigin says where a turn came from; "human" for a typed prompt,
// "task-notification" for the report a background task or agent posts back.
type EntryOrigin struct {
	Kind string `json:"kind"`
}

// UserKind classifies a type=="user" entry. Transcripts predating these
// markers have neither field set, so they fall through to UserTyped and keep
// rendering exactly as before.
type UserKind int

const (
	UserTyped   UserKind = iota // a prompt the person actually wrote
	UserTask                    // a <task-notification> from a background task or agent
	UserCompact                 // the summary injected when the context was compacted
	UserSystem                  // any other system-generated turn
)

// Queued reports a message the person typed while Claude was still working.
func (e Entry) Queued() bool {
	return e.Type == "user" && e.PromptSource == "queued"
}

// UserKind reports what produced this user turn.
func (e Entry) UserKind() UserKind {
	switch {
	case e.IsCompactSummary:
		return UserCompact
	case e.Origin != nil && e.Origin.Kind == "task-notification":
		return UserTask
	case e.PromptSource == "system":
		return UserSystem
	}
	return UserTyped
}

// Message holds a user or assistant turn. Content is either a JSON string or an
// array of blocks, so we keep it raw and normalize via Blocks.
type Message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// Block is a normalized content block. Different block types populate different
// fields (text/thinking -> Text; tool_use -> Name+Input; tool_result -> Content).
type Block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"` // tool_use block id; a subagent run is keyed by it
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	Content   json.RawMessage `json:"content"`
	ToolUseID string          `json:"tool_use_id"`
}

// Blocks normalizes Content into a slice of blocks. A bare string becomes a
// single text block; anything unparseable yields nil.
func (m *Message) Blocks() []Block {
	if m == nil || len(m.Content) == 0 {
		return nil
	}
	var s string
	if err := json.Unmarshal(m.Content, &s); err == nil {
		return []Block{{Type: "text", Text: s}}
	}
	var bs []Block
	if err := json.Unmarshal(m.Content, &bs); err == nil {
		return bs
	}
	return nil
}

// PlainText returns the human-readable text of a block (best effort). thinking
// content lives in either Thinking or Text depending on version; tool_result
// Content may itself be a string or a nested block array.
func (b Block) PlainText() string {
	switch b.Type {
	case "text":
		return b.Text
	case "thinking":
		if b.Thinking != "" {
			return b.Thinking
		}
		return b.Text
	case "tool_result":
		return rawToText(b.Content)
	case "tool_use":
		return string(b.Input)
	}
	return b.Text
}

// rawToText flattens a tool_result content field (string, or array of
// {type,text} blocks) into plain text.
func rawToText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var bs []Block
	if err := json.Unmarshal(raw, &bs); err == nil {
		var sb strings.Builder
		for _, b := range bs {
			if b.Text != "" {
				sb.WriteString(b.Text)
				sb.WriteByte('\n')
			}
		}
		return sb.String()
	}
	return ""
}

// Session is the indexed metadata for one transcript file. The full entry list
// is read lazily (see ReadEntries) so the search index stays lightweight.
type Session struct {
	Path        string
	ID          string
	ProjectPath string // absolute cwd of the session
	Project     string // basename of ProjectPath, for display
	Branch      string
	Summary     string
	AITitle     string
	FirstPrompt string
	Entrypoint  string // "cli", "sdk-ts", ...
	Start       time.Time
	End         time.Time
	MsgCount    int
	ModTime     time.Time

	firstAny string // first user line of any kind (fallback title)
	plain    string // lowercased concatenated text, for substring search
}

// Source is a human label for how the session was launched: "cli" (Claude Code
// CLI) or "tidewave" (SDK/ACP entrypoint, which is how Tidewave drives Claude).
func (s Session) Source() string {
	switch s.Entrypoint {
	case "sdk-ts":
		return "tidewave"
	case "":
		return ""
	default:
		return s.Entrypoint
	}
}

// Badge is a compact tag for the source, for table columns: "tw", "cli", "?".
func (s Session) Badge() string {
	switch s.Entrypoint {
	case "sdk-ts":
		return "tw"
	case "":
		return "?"
	default:
		return s.Entrypoint
	}
}

// Title is the best available one-line label for the session.
func (s Session) Title() string {
	if s.AITitle != "" {
		return s.AITitle
	}
	if s.Summary != "" {
		return s.Summary
	}
	if s.FirstPrompt != "" {
		return s.FirstPrompt
	}
	if s.firstAny != "" {
		return s.firstAny
	}
	return s.ID
}

// SortTime is the key used to order sessions newest-first.
func (s Session) SortTime() time.Time {
	if !s.End.IsZero() {
		return s.End
	}
	return s.ModTime
}

// Matches reports the number of case-insensitive occurrences of q in the
// session's indexed text. q must already be lowercased.
func (s Session) Matches(qLower string) int {
	if qLower == "" {
		return 0
	}
	return strings.Count(s.plain, qLower)
}

// DefaultRoot is ~/.claude/projects.
func DefaultRoot() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "projects")
}

// Scan indexes every *.jsonl transcript under root, newest session first.
func Scan(root string) ([]Session, error) {
	dirs, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var sessions []Session
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		files, _ := filepath.Glob(filepath.Join(root, d.Name(), "*.jsonl"))
		for _, f := range files {
			s, err := scanFile(f, d.Name())
			if err != nil {
				continue // skip unreadable files rather than abort the whole scan
			}
			sessions = append(sessions, s)
		}
	}
	sort.Slice(sessions, func(i, j int) bool {
		return sessions[i].SortTime().After(sessions[j].SortTime())
	})
	return sessions, nil
}

// scanFile builds the metadata + search index for a single transcript.
func scanFile(path, dirName string) (Session, error) {
	f, err := os.Open(path)
	if err != nil {
		return Session{}, err
	}
	defer f.Close()

	s := Session{Path: path}
	if fi, err := f.Stat(); err == nil {
		s.ModTime = fi.ModTime()
	}

	var plain strings.Builder
	sc := bufio.NewScanner(f)
	// Transcript lines can be large (embedded tool output), so grow the buffer.
	sc.Buffer(make([]byte, 1024*1024), 32*1024*1024)

	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		e, ok := decodeEntry(line)
		if !ok {
			continue
		}
		if s.ID == "" && e.SessionID != "" {
			s.ID = e.SessionID
		}
		if s.ProjectPath == "" && e.CWD != "" {
			s.ProjectPath = e.CWD
		}
		if s.Branch == "" && e.GitBranch != "" {
			s.Branch = e.GitBranch
		}
		if s.Entrypoint == "" && e.Entrypoint != "" {
			s.Entrypoint = e.Entrypoint
		}
		if e.Type == "summary" && e.Summary != "" {
			s.Summary = e.Summary
		}
		// Claude Code records an auto-generated session title on type=="ai-title"
		// lines; it can appear several times and be refined, so last-wins.
		if e.Type == "ai-title" && e.AITitle != "" {
			s.AITitle = e.AITitle
		}
		if ts := parseTime(e.Timestamp); !ts.IsZero() {
			if s.Start.IsZero() {
				s.Start = ts
			}
			s.End = ts
		}
		if e.Message == nil {
			continue
		}
		s.MsgCount++
		for _, b := range e.Message.Blocks() {
			txt := b.PlainText()
			if txt == "" {
				continue
			}
			plain.WriteString(txt)
			plain.WriteByte('\n')
			if e.Type == "user" && b.Type == "text" {
				if s.firstAny == "" {
					s.firstAny = firstMeaningfulLine(txt)
				}
				if s.FirstPrompt == "" {
					s.FirstPrompt = cleanPrompt(txt)
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return Session{}, err
	}

	// Subagent transcripts are part of the session's content, so searching has
	// to reach into them — otherwise a session whose only mention of a term is
	// inside an agent's run cannot be found. They do not count towards MsgCount,
	// which stays a measure of the conversation proper.
	indexSubagents(path, &plain)

	if s.ProjectPath != "" {
		s.Project = filepath.Base(s.ProjectPath)
	} else {
		s.Project = strings.TrimPrefix(dirName, "-")
	}
	if s.ID == "" {
		s.ID = strings.TrimSuffix(filepath.Base(path), ".jsonl")
	}
	s.plain = strings.ToLower(plain.String())
	return s, nil
}

// indexSubagents appends the text of every subagent transcript of a session to
// the session's search index.
func indexSubagents(path string, plain *strings.Builder) {
	files, _ := filepath.Glob(filepath.Join(subagentDir(path), "agent-*.jsonl"))
	for _, f := range files {
		es, err := readJSONL(f)
		if err != nil {
			continue
		}
		for _, e := range es {
			if e.Message == nil {
				continue
			}
			for _, b := range e.Message.Blocks() {
				if txt := b.PlainText(); txt != "" {
					plain.WriteString(txt)
					plain.WriteByte('\n')
				}
			}
		}
	}
}

// ReadEntries re-reads and returns every parseable entry of a transcript, in
// order. Used when opening a session for detailed rendering.
//
// Since Claude Code 2.1 a subagent's work is no longer inlined as sidechain
// entries; it lives in its own file under <dir>/<session-id>/subagents/. Those
// transcripts are spliced in right after the tool_use that spawned them, each
// entry tagged with AgentDepth/AgentLabel so renderers can indent and fold
// them. Without this the agent's entire run is invisible — in the transcript
// that prompted this, three agents accounted for 1.9 MB of 5.9 MB.
func ReadEntries(path string) ([]Entry, error) {
	out, err := readJSONL(path)
	if err != nil {
		return nil, err
	}
	agents := readSubagents(path, out)
	if len(agents) == 0 {
		return out, nil
	}
	used := map[string]bool{}
	out = spliceAgents(out, agents, used, 0)
	// An agent whose spawning tool_use is missing (truncated or rewritten
	// transcript) would otherwise vanish silently; append it at the end.
	for _, id := range sortedKeys(agents) {
		if used[id] {
			continue
		}
		used[id] = true
		out = append(out, tagAgent(spliceAgents(agents[id].entries, agents, used, 1), agents[id].label())...)
	}
	return out, nil
}

// readJSONL parses one transcript file, skipping malformed lines.
func readJSONL(path string) ([]Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 32*1024*1024)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		e, ok := decodeEntry(sc.Bytes())
		if !ok {
			continue
		}
		out = append(out, e)
	}
	return out, sc.Err()
}

// decodeEntry parses one transcript line. Only user and assistant turns are
// conversation; any other line that carries a message is Claude Code's own
// bookkeeping and loses it here. Since 2.1.33x, for one, every API request
// is logged as type=="api-request-blob" lines holding the system prompt,
// tool definitions and earlier turns: kept, they rendered as "CLAUDE" blocks,
// counted as messages and made every session match words of the prompt. The
// context among that is recorded once more, in place and readable, on the
// attachment lines (see Context).
func decodeEntry(line []byte) (Entry, bool) {
	var e Entry
	if err := json.Unmarshal(line, &e); err != nil {
		return e, false
	}
	if e.Type != "user" && e.Type != "assistant" {
		e.Message = nil
	}
	if e.Type == "attachment" && e.Attachment != nil && e.Attachment.Type == "queued_command" {
		queuedTurn(&e)
	}
	if e.Type != "attachment" || e.Attachment == nil || notContext[e.Attachment.Type] {
		e.Rendered = nil // keeps only what Context can use
	}
	return e, true
}

// queuedTurn turns a queued_command attachment into the user turn it is.
// Newer Claude Code versions deliver a message sent while Claude is working
// inside the running turn, as such an attachment, where older ones wrote a
// user line with promptSource "queued" — and background tasks and agents
// report back the same way. The entry is given the markers a user line of
// that origin would carry, so every view treats both forms alike; MidTurn
// keeps it from ending Claude's turn, which goes on after it.
func queuedTurn(e *Entry) {
	a := e.Attachment
	var text string
	if json.Unmarshal(a.Prompt, &text) == nil && strings.TrimSpace(text) == "" {
		return
	}
	if len(a.Prompt) == 0 || a.Prompt[0] != '"' && a.Prompt[0] != '[' {
		return
	}
	e.Type = "user"
	e.Message = &Message{Role: "user", Content: a.Prompt}
	e.MidTurn = true
	switch {
	case a.Origin != nil && a.Origin.Kind == "human" || a.Origin == nil && a.CommandMode == "prompt" && !a.IsMeta:
		e.Origin, e.PromptSource = &EntryOrigin{Kind: "human"}, "queued"
	case a.CommandMode == "task-notification" || a.Origin != nil && a.Origin.Kind == "task-notification":
		e.Origin, e.PromptSource = &EntryOrigin{Kind: "task-notification"}, "system"
	default:
		e.Origin, e.PromptSource = a.Origin, "system"
	}
}

// subagent is one agent-*.jsonl transcript plus the agent-*.meta.json beside it.
type subagent struct {
	agentType   string
	description string
	entries     []Entry
}

// label is the one-line heading shown where the agent's run is spliced in.
func (a subagent) label() string {
	switch {
	case a.agentType != "" && a.description != "":
		return a.agentType + " · " + a.description
	case a.description != "":
		return a.description
	case a.agentType != "":
		return a.agentType
	}
	return "agent"
}

// subagentDir is <dir>/<session-id>/subagents for a transcript at <dir>/<id>.jsonl.
func subagentDir(path string) string {
	id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	return filepath.Join(filepath.Dir(path), id, "subagents")
}

// readSubagents loads every subagent transcript belonging to a session, keyed
// by the tool_use id that spawned it. entries is only used to fall back on the
// session id when the file name cannot supply one.
func readSubagents(path string, entries []Entry) map[string]subagent {
	files, _ := filepath.Glob(filepath.Join(subagentDir(path), "agent-*.jsonl"))
	if len(files) == 0 {
		return nil
	}
	out := map[string]subagent{}
	for _, f := range files {
		var meta struct {
			AgentType   string `json:"agentType"`
			Description string `json:"description"`
			ToolUseID   string `json:"toolUseId"`
		}
		if raw, err := os.ReadFile(strings.TrimSuffix(f, ".jsonl") + ".meta.json"); err == nil {
			_ = json.Unmarshal(raw, &meta)
		}
		es, err := readJSONL(f)
		if err != nil || len(es) == 0 {
			continue
		}
		key := meta.ToolUseID
		if key == "" {
			key = strings.TrimSuffix(filepath.Base(f), ".jsonl")
		}
		out[key] = subagent{agentType: meta.AgentType, description: meta.Description, entries: es}
	}
	return out
}

// spliceAgents inserts each agent's transcript after the tool_use that spawned
// it. depth guards against an agent referring (directly or through metadata
// damage) back into its own chain.
func spliceAgents(entries []Entry, agents map[string]subagent, used map[string]bool, depth int) []Entry {
	if depth > 4 {
		return entries
	}
	out := make([]Entry, 0, len(entries))
	for _, e := range entries {
		out = append(out, e)
		if e.Message == nil {
			continue
		}
		for _, b := range e.Message.Blocks() {
			if b.Type != "tool_use" || b.ID == "" || used[b.ID] {
				continue
			}
			a, ok := agents[b.ID]
			if !ok {
				continue
			}
			used[b.ID] = true
			out = append(out, tagAgent(spliceAgents(a.entries, agents, used, depth+1), a.label())...)
		}
	}
	return out
}

// tagAgent pushes a run of entries one level deeper and names the level it
// just entered, leaving labels of nested agents untouched.
func tagAgent(entries []Entry, label string) []Entry {
	for i := range entries {
		entries[i].AgentDepth++
		if entries[i].AgentLabel == "" {
			entries[i].AgentLabel = label
		}
	}
	return entries
}

func sortedKeys(m map[string]subagent) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// firstMeaningfulLine returns the first line of s that looks like real prose,
// skipping empty lines and command/markup wrappers, so a session's title is not
// "<command-name>" or a lone slash-command.
func firstMeaningfulLine(s string) string {
	for _, ln := range strings.Split(s, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "<") || strings.HasPrefix(ln, "/") {
			continue
		}
		return ln
	}
	return strings.TrimSpace(strings.SplitN(s, "\n", 2)[0])
}

// cleanPrompt returns the first line of a user turn that reads like a real
// prompt, skipping the wrapper noise that /resume and slash-commands inject
// (<local-command-caveat>, <command-name>, <system-reminder>, "Caveat:",
// interrupt notices). Returns "" when the whole turn is such noise.
func cleanPrompt(s string) string {
	for _, ln := range strings.Split(s, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "<") || strings.HasPrefix(ln, "/") ||
			strings.HasPrefix(ln, "Caveat:") || strings.HasPrefix(ln, "[Request interrupted") ||
			strings.HasPrefix(ln, "command-") || strings.HasPrefix(ln, "DO NOT") {
			continue
		}
		return ln
	}
	return ""
}
