package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"inspector_claude/internal/session"
)

// pdfFixture is a small transcript exercising the markdown constructs the PDF
// renderer handles, plus one technical block of each kind.
func pdfFixture() []session.Entry {
	msg := func(role string, blocks ...session.Block) *session.Message {
		raw, err := json.Marshal(blocks)
		if err != nil {
			panic(err)
		}
		return &session.Message{Role: role, Content: raw}
	}
	return []session.Entry{
		{Type: "user", Message: msg("user", session.Block{Type: "text", Text: "Wie geht das?"})},
		{Type: "assistant", Message: msg("assistant",
			session.Block{Type: "thinking", Thinking: "kurz überlegen"},
			session.Block{Type: "text", Text: "Ich schaue kurz nach."},
			session.Block{Type: "tool_use", Name: "Bash", Input: json.RawMessage(`{"command":"ls -l"}`)},
		)},
		{Type: "user", Message: msg("user",
			session.Block{Type: "tool_result", Content: json.RawMessage(`"total 0"`)},
		)},
		{Type: "assistant", Message: msg("assistant", session.Block{Type: "text", Text: strings.Join([]string{
			"## Ergebnis",
			"",
			"Ein Absatz mit **fett**, *kursiv* und `code`.",
			"",
			"- erster Punkt",
			"- zweiter Punkt",
			"",
			"1. eins",
			"2. zwei",
			"",
			"> ein Zitat",
			"",
			"| a | b |",
			"|---|---|",
			"| 1 | 2 |",
			"",
			"```go",
			"func main() {}",
			"```",
		}, "\n")})},
		{Type: "user", Message: msg("user", session.Block{Type: "text", Text: "Danke!"})},
	}
}

func pdfTestSession() session.Session {
	return session.Session{
		ID:          "11111111-2222-3333-4444-555555555555",
		Project:     "demo",
		ProjectPath: "/home/dev/demo",
		Branch:      "main",
		FirstPrompt: "Wie geht das?",
		Start:       time.Date(2026, 10, 5, 9, 30, 0, 0, time.UTC),
	}
}

func TestRenderSessionPDF(t *testing.T) {
	data, err := renderSessionPDF(pdfTestSession(), pdfFixture(), pdfQA)
	if err != nil {
		t.Fatalf("renderSessionPDF: %v", err)
	}
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		t.Errorf("output does not start with a PDF header: %q", data[:min(8, len(data))])
	}
	if !bytes.Contains(data, []byte("%%EOF")) {
		t.Error("output has no EOF trailer")
	}
}

// The detail levels must be strictly additive: more detail, more content.
func TestRenderSessionPDFDetailLevels(t *testing.T) {
	s, entries := pdfTestSession(), pdfFixture()
	var sizes []int
	for _, lvl := range []int{pdfQA, pdfSteps, pdfTech} {
		data, err := renderSessionPDF(s, entries, lvl)
		if err != nil {
			t.Fatalf("detail %d: %v", lvl, err)
		}
		sizes = append(sizes, len(data))
	}
	for i := 1; i < len(sizes); i++ {
		if sizes[i] <= sizes[i-1] {
			t.Errorf("detail %d (%d bytes) is not larger than detail %d (%d bytes)",
				i, sizes[i], i-1, sizes[i-1])
		}
	}
}

// The two layout passes must agree: the second one only fills in page numbers,
// so every table of contents entry has to end up on a real page.
func TestPDFTOCPagesResolved(t *testing.T) {
	entries := pdfFixture()
	toc := pdfTOCEntries(entries)
	if len(toc) != 3 { // two questions + one final answer
		t.Fatalf("got %d TOC entries, want 3", len(toc))
	}
	if toc[0].Kind != "user" || toc[1].Kind != "assistant" {
		t.Errorf("unexpected TOC kinds: %q, %q", toc[0].Kind, toc[1].Kind)
	}
	if _, err := buildPDF(pdfTestSession(), entries, pdfQA, toc); err != nil {
		t.Fatalf("buildPDF: %v", err)
	}
	for i, e := range toc {
		if e.Page < 1 {
			t.Errorf("TOC entry %d (%q) has no page", i, e.Label)
		}
	}
}

func TestParseInline(t *testing.T) {
	runs := parseInline("plain **bold `c` ** *it* `x`")
	var got []string
	for _, r := range runs {
		switch {
		case r.code:
			got = append(got, "code("+r.text+")")
		case r.bold && r.ital:
			got = append(got, "bi("+r.text+")")
		case r.bold:
			got = append(got, "b("+r.text+")")
		case r.ital:
			got = append(got, "i("+r.text+")")
		default:
			got = append(got, "p("+r.text+")")
		}
	}
	want := "p(plain ) b(bold ) code(c) b( ) p( ) i(it) p( ) code(x)"
	if strings.Join(got, " ") != want {
		t.Errorf("parseInline =\n  %s\nwant\n  %s", strings.Join(got, " "), want)
	}
}

func TestSanitizePDF(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain ascii", "plain ascii"},
		{"Grüße — schön", "Grüße — schön"}, // covered by the embedded font
		{"a→b", "a→b"},                     // arrow has a glyph, kept as is
		{"✓ done", "[x] done"},             // no glyph, mapped to a stand-in
		{"ship 🚀 it", "ship  it"},          // emoji dropped, not boxed
		{"a\tb", "a    b"},
		{"line\rbreak", "line break"},
	}
	for _, c := range cases {
		if got := sanitizePDF(c.in); got != c.want {
			t.Errorf("sanitizePDF(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestExpandTabs(t *testing.T) {
	if got := expandTabs("a\tb\n\tc"); got != "a   b\n    c" {
		t.Errorf("expandTabs = %q", got)
	}
	if got := expandTabs("no tabs"); got != "no tabs" {
		t.Errorf("expandTabs changed a tab-free string: %q", got)
	}
}
