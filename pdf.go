package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"inspector_claude/internal/session"

	"github.com/go-pdf/fpdf"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gobolditalic"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/gomonobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"
)

// Detail levels for the PDF, mirroring the HTML view's "t" key. The default is
// pdfQA: a readable transcript with no technical sections at all.
const (
	pdfQA    = 0 // questions + final answers
	pdfSteps = 1 // + Claude's intermediate narration
	pdfTech  = 2 // + thinking, tool calls and tool results
)

// Page geometry, in millimetres (the document unit).
const (
	pdfMarginL = 20.0
	pdfMarginR = 20.0
	pdfMarginT = 18.0
	pdfMarginB = 16.0
)

// Font sizes, in points.
const (
	pdfBodyPt  = 10.0
	pdfTablePt = 8.8
	pdfCodePt  = 8.0
	pdfMetaPt  = 8.0
	pdfRolePt  = 8.5
	pdfTitlePt = 16.0
)

type rgb [3]int

// The palette mirrors the HTML view's light theme — printed output is always
// light, whatever the screen is set to.
var (
	pdfFG     = rgb{31, 35, 40}
	pdfDim    = rgb{106, 106, 106}
	pdfAccent = rgb{0, 89, 179}
	pdfUser   = rgb{10, 125, 26}
	pdfClaude = rgb{130, 80, 223}
	pdfCodeBG = rgb{242, 242, 245}
	pdfBorder = rgb{216, 222, 228}
)

// savePDF renders a session to a PDF file (one per session id, overwritten on
// each call) under TMPDIR and returns its path.
func savePDF(s session.Session, entries []session.Entry, detail int) (string, error) {
	data, err := renderSessionPDF(s, entries, detail)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(os.TempDir(), "inspector_claude")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, s.ID+".pdf")
	if err := os.WriteFile(path, data, 0644); err != nil {
		return "", err
	}
	return path, nil
}

// renderSessionPDF produces a complete PDF document for one session.
//
// It lays the document out twice: the first pass learns which page each table
// of contents entry lands on, the second prints those page numbers. Every TOC
// entry occupies exactly one line (labels are clipped to fit, page numbers live
// in a fixed-width column), so both passes paginate identically.
func renderSessionPDF(s session.Session, entries []session.Entry, detail int) ([]byte, error) {
	toc := pdfTOCEntries(entries)
	if _, err := buildPDF(s, entries, detail, toc); err != nil {
		return nil, err
	}
	return buildPDF(s, entries, detail, toc)
}

// pdfTOCEntry is one line of the table of contents. Page is filled in by the
// first layout pass; Link is an internal PDF link made clickable in the viewer.
type pdfTOCEntry struct {
	Kind  string // "user" or "assistant"
	Label string
	Page  int
	Link  int
}

// pdfTOCEntries indexes the questions and final answers of a session — the same
// selection the HTML view's table of contents shows.
func pdfTOCEntries(entries []session.Entry) []pdfTOCEntry {
	isAnswer := answerTextBlocks(entries)
	asstN := 0
	var out []pdfTOCEntry
	for _, e := range entries {
		if e.Message == nil || e.AgentDepth > 0 {
			continue
		}
		for _, blk := range e.Message.Blocks() {
			if blk.Type != "text" || strings.TrimSpace(blk.Text) == "" {
				continue
			}
			if e.Type == "user" {
				// Only real questions belong in the index; a task notification
				// or the compaction summary is not one.
				if e.UserKind() == session.UserTyped {
					out = append(out, pdfTOCEntry{Kind: "user", Label: tocLabel(blk.Text)})
				}
				continue
			}
			if isAnswer[asstN] {
				out = append(out, pdfTOCEntry{Kind: "assistant", Label: tocLabel(blk.Text)})
			}
			asstN++
		}
	}
	return out
}

// buildPDF renders one complete layout pass, updating toc[i].Page as it goes.
func buildPDF(s session.Session, entries []session.Entry, detail int, toc []pdfTOCEntry) ([]byte, error) {
	d := newPDFDoc(oneLine(s.Title()))
	for i := range toc {
		toc[i].Link = d.pdf.AddLink()
	}
	d.pdf.AddPage()
	d.titleBlock(s)
	if d.tableOfContents(toc) {
		d.pdf.AddPage()
	}
	d.body(entries, detail, toc)

	if err := d.pdf.Error(); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := d.pdf.Output(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// pdfDoc wraps the fpdf document with the geometry and the small set of drawing
// helpers the markdown renderer below is built from.
type pdfDoc struct {
	pdf   *fpdf.Fpdf
	left  float64 // left margin
	width float64 // usable content width
}

func newPDFDoc(title string) *pdfDoc {
	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(pdfMarginL, pdfMarginT, pdfMarginR)
	pdf.SetAutoPageBreak(true, pdfMarginB)
	pdf.SetTitle(title, true)
	pdf.SetCreator("inspector_claude", true)

	// The Go fonts are compiled into the binary, so the PDF export keeps the
	// project's "single static binary, no runtime dependencies" property. fpdf
	// embeds only the glyphs actually used, so the files stay small.
	pdf.AddUTF8FontFromBytes("go", "", goregular.TTF)
	pdf.AddUTF8FontFromBytes("go", "B", gobold.TTF)
	pdf.AddUTF8FontFromBytes("go", "I", goitalic.TTF)
	pdf.AddUTF8FontFromBytes("go", "BI", gobolditalic.TTF)
	pdf.AddUTF8FontFromBytes("mono", "", gomono.TTF)
	pdf.AddUTF8FontFromBytes("mono", "B", gomonobold.TTF)

	w, _ := pdf.GetPageSize()
	d := &pdfDoc{pdf: pdf, left: pdfMarginL, width: w - pdfMarginL - pdfMarginR}

	pdf.AliasNbPages("{nb}")
	pdf.SetFooterFunc(func() {
		pdf.SetY(-12)
		pdf.SetFont("go", "", pdfMetaPt)
		d.setText(pdfDim)
		pdf.CellFormat(d.width, 6, fmt.Sprintf("%d / {nb}", pdf.PageNo()), "", 0, "C", false, 0, "")
	})
	return d
}

// --- small drawing helpers --------------------------------------------------

func (d *pdfDoc) setText(c rgb) { d.pdf.SetTextColor(c[0], c[1], c[2]) }
func (d *pdfDoc) setFill(c rgb) { d.pdf.SetFillColor(c[0], c[1], c[2]) }
func (d *pdfDoc) setDraw(c rgb) { d.pdf.SetDrawColor(c[0], c[1], c[2]) }

// bottom is the y below which content must break to the next page.
func (d *pdfDoc) bottom() float64 {
	_, h := d.pdf.GetPageSize()
	return h - pdfMarginB
}

// ensure starts a new page unless h millimetres still fit on the current one.
func (d *pdfDoc) ensure(h float64) {
	if d.pdf.GetY()+h > d.bottom() {
		d.pdf.AddPage()
	}
}

// lineHeight is the leading for a given font size.
func (d *pdfDoc) lineHeight(pt float64) float64 { return d.pdf.PointConvert(pt * 1.45) }

// tint blends a colour towards white, for the soft role-line backgrounds.
func tint(c rgb, f float64) rgb {
	out := rgb{}
	for i, v := range c {
		out[i] = 255 - int(float64(255-v)*f)
	}
	return out
}

// --- document furniture -----------------------------------------------------

// titleBlock prints the session title and its metadata line, closed by a rule.
func (d *pdfDoc) titleBlock(s session.Session) {
	d.pdf.SetFont("go", "B", pdfTitlePt)
	d.setText(pdfAccent)
	d.pdf.SetX(d.left)
	d.pdf.MultiCell(d.width, d.lineHeight(pdfTitlePt), sanitizePDF(oneLine(s.Title())), "", "L", false)

	meta := []string{s.Project, s.ID}
	if s.Branch != "" {
		meta = append(meta, s.Branch)
	}
	if !s.Start.IsZero() {
		meta = append(meta, s.Start.Format("2006-01-02 15:04"))
	}
	d.pdf.SetFont("go", "", pdfMetaPt)
	d.setText(pdfDim)
	d.pdf.SetX(d.left)
	d.pdf.MultiCell(d.width, d.lineHeight(pdfMetaPt), sanitizePDF(strings.Join(meta, "  ·  ")), "", "L", false)

	y := d.pdf.GetY() + 1.5
	d.setDraw(pdfBorder)
	d.pdf.SetLineWidth(0.3)
	d.pdf.Line(d.left, y, d.left+d.width, y)
	d.pdf.SetY(y + 4)
	d.setText(pdfFG)
}

// tableOfContents prints the question/answer index and reports whether it drew
// anything (a handful of turns is not worth a page of its own).
func (d *pdfDoc) tableOfContents(toc []pdfTOCEntry) bool {
	if len(toc) < 3 {
		return false
	}
	const numW = 9.0
	const markW = 4.5
	lh := d.lineHeight(pdfRolePt)

	d.pdf.SetFont("go", "B", pdfMetaPt)
	d.setText(pdfDim)
	d.pdf.SetX(d.left)
	d.pdf.CellFormat(d.width, lh, "TABLE OF CONTENTS", "", 1, "L", false, 0, "")
	d.pdf.Ln(1.5)

	for _, t := range toc {
		d.ensure(lh)
		mark, col := "▶", pdfUser
		if t.Kind == "assistant" {
			mark, col = "●", pdfClaude
		}
		d.pdf.SetX(d.left)
		d.pdf.SetFont("go", "", pdfRolePt-1)
		d.setText(col)
		d.pdf.CellFormat(markW, lh, sanitizePDF(mark), "", 0, "L", false, t.Link, "")

		label := t.Label
		if label == "" {
			label = "…"
		}
		d.pdf.SetFont("go", "", pdfRolePt)
		d.setText(pdfFG)
		d.pdf.CellFormat(d.width-markW-numW, lh, d.clipTo(sanitizePDF(label), d.width-markW-numW-2), "", 0, "L", false, t.Link, "")

		num := ""
		if t.Page > 0 {
			num = strconv.Itoa(t.Page)
		}
		d.setText(pdfDim)
		d.pdf.CellFormat(numW, lh, num, "", 1, "R", false, t.Link, "")
	}
	d.setText(pdfFG)
	return true
}

// clipTo shortens s with an ellipsis until it fits w millimetres in the current
// font, so a TOC line never wraps (which would break the two-pass pagination).
func (d *pdfDoc) clipTo(s string, w float64) string {
	if d.pdf.GetStringWidth(s) <= w {
		return s
	}
	r := []rune(s)
	for len(r) > 1 {
		r = r[:len(r)-1]
		if d.pdf.GetStringWidth(string(r)+"…") <= w {
			break
		}
	}
	return strings.TrimRight(string(r), " ") + "…"
}

// --- the conversation -------------------------------------------------------

// body walks the transcript and prints the turns the detail level asks for.
func (d *pdfDoc) body(entries []session.Entry, detail int, toc []pdfTOCEntry) {
	isAnswer := answerTextBlocks(entries)
	asstN, tocN := 0, 0

	// anchor links the next TOC entry to the spot about to be printed.
	anchor := func() {
		if tocN >= len(toc) {
			return
		}
		d.pdf.SetLink(toc[tocN].Link, d.pdf.GetY()-3, -1)
		toc[tocN].Page = d.pdf.PageNo()
		tocN++
	}

	// A subagent's transcript is gathered as its entries stream past and printed
	// as one technical block (detail 2), mirroring the HTML view's fold.
	var agentBuf []session.Entry
	agentLabel := ""
	flushAgent := func() {
		if len(agentBuf) == 0 {
			return
		}
		if detail >= pdfTech {
			d.techBlock("⚙ agent · "+agentLabel, plainEntries(agentBuf))
		}
		agentBuf, agentLabel = nil, ""
	}

	// Context Claude Code injected is named, not printed (see context.go).
	var ctx []session.ContextPart
	flushContext := func() {
		if len(ctx) > 0 && detail >= pdfTech {
			d.techBlock("⚙ context", contextKinds(ctx)+" · "+contextSize(ctx))
		}
		ctx = nil
	}

	for _, e := range entries {
		if e.AgentDepth > 0 {
			flushContext()
			if agentLabel == "" {
				agentLabel = e.AgentLabel
			}
			agentBuf = append(agentBuf, e)
			continue
		}
		flushAgent()
		if parts := e.Context(); parts != nil {
			ctx = append(ctx, parts...)
			continue
		}
		if e.Message == nil {
			continue
		}
		flushContext()
		for _, blk := range e.Message.Blocks() {
			switch blk.Type {
			case "text":
				if strings.TrimSpace(blk.Text) == "" {
					continue
				}
				if e.Type == "user" {
					// Machine-written user turns are technical material, not a
					// question; they must not wear the "You" bar.
					if k := e.UserKind(); k != session.UserTyped {
						if detail >= pdfTech {
							d.techBlock(metaHeader(k), blk.Text)
						}
						continue
					}
					d.ensure(d.lineHeight(pdfBodyPt) * 2)
					anchor()
					label := "You"
					if e.Queued() {
						label += " · " + queuedNote
					}
					d.roleBar(label, pdfUser, true)
					d.markdown(blk.Text)
					continue
				}
				answer := isAnswer[asstN]
				asstN++
				if !answer && detail < pdfSteps {
					continue
				}
				d.ensure(d.lineHeight(pdfBodyPt) * 2)
				if answer {
					anchor()
				}
				d.roleBar("Claude", pdfClaude, answer)
				d.markdown(blk.Text)
			case "thinking":
				if detail < pdfTech {
					continue
				}
				if txt := strings.TrimSpace(blk.PlainText()); txt != "" {
					d.techBlock("· thinking", blk.PlainText())
				}
			case "tool_use":
				if detail < pdfTech {
					continue
				}
				d.techBlock("⚙ "+blk.Name, summarizeInput(blk.Input))
			case "tool_result":
				if detail < pdfTech {
					continue
				}
				if txt := strings.TrimRight(blk.PlainText(), "\n"); strings.TrimSpace(txt) != "" {
					d.techBlock("⎿ result", truncate(txt, 4000))
				}
			}
		}
	}
	flushAgent()
	flushContext()
}

// roleBar prints a "You" / "Claude" line. Answers and questions get the soft
// tinted background of the HTML view; intermediate narration gets none.
func (d *pdfDoc) roleBar(label string, col rgb, filled bool) {
	const h = 6.0
	d.pdf.Ln(2)
	d.ensure(h + d.lineHeight(pdfBodyPt))
	y := d.pdf.GetY()
	if filled {
		t := tint(col, 0.12)
		d.setFill(t)
		d.pdf.RoundedRect(d.left, y, d.width, h, 1.2, "1234", "F")
	}
	d.pdf.SetFont("go", "B", pdfRolePt)
	d.setText(col)
	d.pdf.SetXY(d.left+2.5, y)
	d.pdf.CellFormat(d.width-5, h, strings.ToUpper(label), "", 1, "L", false, 0, "")
	d.pdf.Ln(1.5)
	d.setText(pdfFG)
}

// techBlock prints one thinking / tool-call / tool-result section (detail 2).
func (d *pdfDoc) techBlock(summary, body string) {
	lh := d.lineHeight(pdfCodePt)
	d.ensure(lh * 3)
	d.pdf.SetFont("go", "I", pdfCodePt+0.5)
	d.setText(pdfDim)
	d.pdf.SetX(d.left)
	d.pdf.CellFormat(d.width, lh, sanitizePDF(summary), "", 1, "L", false, 0, "")
	d.codeBlock(body)
}

// --- markdown ---------------------------------------------------------------

// markdown renders one text block: fenced code, tables, headings, lists,
// blockquotes and paragraphs. It mirrors mdToHTML's block grammar.
func (d *pdfDoc) markdown(text string) {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	lh := d.lineHeight(pdfBodyPt)
	var para []string

	flushPara := func() {
		if len(para) == 0 {
			return
		}
		d.paragraph(strings.Join(para, "\n"), lh)
		para = para[:0]
	}

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trim := strings.TrimSpace(line)

		switch {
		case strings.HasPrefix(trim, "```"):
			flushPara()
			var code []string
			i++
			for i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```") {
				code = append(code, lines[i])
				i++
			}
			d.codeBlock(strings.Join(code, "\n"))

		case strings.Contains(line, "|") && i+1 < len(lines) && isTableSep(lines[i+1]):
			flushPara()
			i += d.table(lines[i:]) - 1

		case trim == "":
			flushPara()

		case isHeading(trim):
			flushPara()
			n := 0
			for n < len(trim) && trim[n] == '#' {
				n++
			}
			d.heading(n, headingText(trim))

		case bulletPrefix(trim):
			flushPara()
			d.listItem("•", trim[2:], lh)

		case numberedPrefix(trim):
			flushPara()
			d.listItem(trim[:strings.Index(trim, ".")+1], afterNumber(trim), lh)

		case strings.HasPrefix(trim, "> "):
			flushPara()
			d.blockquote(strings.TrimPrefix(trim, "> "), lh)

		default:
			para = append(para, line)
		}
	}
	flushPara()
}

// paragraph prints one paragraph; its source lines are kept as separate lines,
// matching the HTML view's <br> between them.
func (d *pdfDoc) paragraph(text string, lh float64) {
	d.ensure(lh)
	for _, line := range strings.Split(text, "\n") {
		d.pdf.SetX(d.left)
		d.inline(line, pdfBodyPt, lh, "", pdfFG)
		d.pdf.Ln(lh)
	}
	d.pdf.Ln(1.2)
}

func (d *pdfDoc) heading(level int, text string) {
	size := map[int]float64{1: 14, 2: 12.5, 3: 11.5}[level]
	if size == 0 {
		size = 10.8
	}
	lh := d.lineHeight(size)
	d.ensure(lh * 2)
	d.pdf.Ln(2)
	d.pdf.SetX(d.left)
	d.inline(text, size, lh, "B", pdfFG)
	d.pdf.Ln(lh)
	d.pdf.Ln(0.8)
}

// listItem prints a bullet or numbered item, hanging-indented so wrapped lines
// line up under the text rather than under the marker.
func (d *pdfDoc) listItem(marker, text string, lh float64) {
	const markW = 6.0
	const gap = 1.5
	d.ensure(lh)
	d.pdf.SetFont("go", "", pdfBodyPt)
	d.setText(pdfDim)
	d.pdf.SetX(d.left)
	d.pdf.CellFormat(markW, lh, sanitizePDF(marker), "", 0, "R", false, 0, "")

	d.pdf.SetLeftMargin(d.left + markW + gap)
	d.pdf.SetX(d.left + markW + gap)
	d.inline(text, pdfBodyPt, lh, "", pdfFG)
	d.pdf.Ln(lh)
	d.pdf.SetLeftMargin(d.left)
}

// blockquote prints an indented, dimmed italic quote with a rule down its left
// edge (drawn afterwards, and only when the quote did not cross a page).
func (d *pdfDoc) blockquote(text string, lh float64) {
	const ind = 5.0
	d.ensure(lh)
	page, top := d.pdf.PageNo(), d.pdf.GetY()
	d.pdf.SetLeftMargin(d.left + ind)
	d.pdf.SetX(d.left + ind)
	d.inline(text, pdfBodyPt, lh, "I", pdfDim)
	d.pdf.Ln(lh)
	d.pdf.SetLeftMargin(d.left)
	if d.pdf.PageNo() == page {
		d.setFill(pdfBorder)
		d.pdf.Rect(d.left+1.2, top+0.8, 0.7, d.pdf.GetY()-top-1.6, "F")
	}
	d.setText(pdfFG)
}

// inline writes a run of markdown text, flowing across lines and pages, with
// `code`, **bold** and *italic* picked out. pt is the block's font size, lh its
// leading, and baseStyle ("" / "B" / "I") the style the surrounding block
// imposes on top of the inline markup.
func (d *pdfDoc) inline(text string, pt, lh float64, baseStyle string, col rgb) {
	for _, r := range parseInline(text) {
		if r.code {
			d.pdf.SetFont("mono", "", pt-1.3)
			d.setText(pdfAccent)
		} else {
			d.pdf.SetFont("go", mergeStyle(baseStyle, r.bold, r.ital), pt)
			d.setText(col)
		}
		d.pdf.Write(lh, sanitizePDF(r.text))
	}
	d.setText(pdfFG)
}

// mergeStyle combines the block's base style with the inline emphasis, in the
// "B then I" order fpdf expects.
func mergeStyle(base string, bold, ital bool) string {
	b := bold || strings.Contains(base, "B")
	i := ital || strings.Contains(base, "I")
	s := ""
	if b {
		s += "B"
	}
	if i {
		s += "I"
	}
	return s
}

// inlineRun is a piece of text with uniform styling.
type inlineRun struct {
	text string
	bold bool
	ital bool
	code bool
}

// parseInline splits markdown inline markup into styled runs. It mirrors
// inlineHTML, which does the same job straight into HTML tags.
func parseInline(s string) []inlineRun { return inlineRuns(s, false, false) }

func inlineRuns(s string, bold, ital bool) []inlineRun {
	rs := []rune(s)
	var out []inlineRun
	var plain strings.Builder
	flush := func() {
		if plain.Len() > 0 {
			out = append(out, inlineRun{text: plain.String(), bold: bold, ital: ital})
			plain.Reset()
		}
	}
	for i := 0; i < len(rs); i++ {
		switch {
		case rs[i] == '`':
			if j := idxRune(rs, '`', i+1); j > i {
				flush()
				out = append(out, inlineRun{text: string(rs[i+1 : j]), code: true})
				i = j
				continue
			}
		case rs[i] == '*' && i+1 < len(rs) && rs[i+1] == '*':
			if j := idxSeq(rs, i+2); j > i {
				flush()
				out = append(out, inlineRuns(string(rs[i+2:j]), true, ital)...)
				i = j + 1
				continue
			}
		case rs[i] == '*':
			if j := idxRune(rs, '*', i+1); j > i {
				flush()
				out = append(out, inlineRuns(string(rs[i+1:j]), bold, true)...)
				i = j
				continue
			}
		}
		plain.WriteRune(rs[i])
	}
	flush()
	return out
}

// codeBlock prints verbatim text in a monospaced, tinted box. The box is drawn
// line by line, so it survives page breaks instead of being clipped by one.
func (d *pdfDoc) codeBlock(code string) {
	const padX = 2.5
	const padY = 1.6
	d.pdf.SetFont("mono", "", pdfCodePt)
	lh := d.lineHeight(pdfCodePt)
	lines := d.wrapMono(expandTabs(strings.TrimRight(code, "\n")), d.width-2*padX)
	if len(lines) == 0 {
		return
	}

	d.ensure(lh + 2*padY)
	d.band(padY)
	for _, ln := range lines {
		if d.pdf.GetY()+lh > d.bottom() {
			d.band(padY)
			d.pdf.AddPage()
			d.pdf.SetFont("mono", "", pdfCodePt)
			d.band(padY)
		}
		y := d.pdf.GetY()
		d.setFill(pdfCodeBG)
		d.pdf.Rect(d.left, y, d.width, lh, "F")
		d.setText(pdfFG)
		d.pdf.SetXY(d.left+padX, y)
		d.pdf.CellFormat(d.width-2*padX, lh, sanitizePDF(ln), "", 1, "L", false, 0, "")
	}
	d.band(padY)
	d.pdf.Ln(2)
	d.setText(pdfFG)
}

// band fills h millimetres of background, the padding above and below a code box.
func (d *pdfDoc) band(h float64) {
	y := d.pdf.GetY()
	d.setFill(pdfCodeBG)
	d.pdf.Rect(d.left, y, d.width, h, "F")
	d.pdf.SetY(y + h)
}

// wrapMono hard-wraps verbatim lines to w millimetres in the current font,
// preferring a break at whitespace when one sits in the last third of the line.
func (d *pdfDoc) wrapMono(text string, w float64) []string {
	var out []string
	for _, src := range strings.Split(text, "\n") {
		r := []rune(src)
		for {
			if d.pdf.GetStringWidth(string(r)) <= w {
				out = append(out, string(r))
				break
			}
			n := len(r)
			for n > 1 && d.pdf.GetStringWidth(string(r[:n])) > w {
				n--
			}
			cut := n
			for b := n - 1; b > n*2/3; b-- {
				if r[b] == ' ' || r[b] == '\t' {
					cut = b + 1
					break
				}
			}
			out = append(out, string(r[:cut]))
			r = r[cut:]
		}
	}
	return out
}

// table renders a markdown table and returns how many source lines it consumed.
func (d *pdfDoc) table(src []string) int {
	header := splitCellsRaw(src[0])
	consumed := 2
	var rows [][]string
	for i := 2; i < len(src); i++ {
		if !strings.Contains(src[i], "|") {
			break
		}
		rows = append(rows, splitCellsRaw(src[i]))
		consumed++
	}

	ncol := len(header)
	for _, r := range rows {
		if len(r) > ncol {
			ncol = len(r)
		}
	}
	if ncol == 0 {
		return consumed
	}

	// Columns are sized by their widest cell, then scaled to the text width.
	d.pdf.SetFont("go", "", pdfTablePt)
	widths := make([]float64, ncol)
	measure := func(cells []string, style string) {
		d.pdf.SetFont("go", style, pdfTablePt)
		for i := 0; i < ncol && i < len(cells); i++ {
			if w := d.pdf.GetStringWidth(sanitizePDF(stripMarkers(cells[i]))) + 5; w > widths[i] {
				widths[i] = w
			}
		}
	}
	measure(header, "B")
	for _, r := range rows {
		measure(r, "")
	}
	total := 0.0
	for _, w := range widths {
		total += w
	}
	for i := range widths {
		widths[i] *= d.width / total
	}

	lh := d.lineHeight(pdfTablePt)
	d.pdf.Ln(1)
	d.tableRow(header, widths, lh, true)
	for _, r := range rows {
		d.tableRow(r, widths, lh, false)
	}
	d.pdf.Ln(2)
	d.setText(pdfFG)
	return consumed
}

// tableRow draws one row, wrapping cell text and growing the row to fit.
func (d *pdfDoc) tableRow(cells []string, widths []float64, lh float64, head bool) {
	style := ""
	if head {
		style = "B"
	}
	d.pdf.SetFont("go", style, pdfTablePt)

	wrapped := make([][]string, len(widths))
	rowLines := 1
	for i := range widths {
		txt := ""
		if i < len(cells) {
			txt = sanitizePDF(stripMarkers(cells[i]))
		}
		wrapped[i] = d.pdf.SplitText(txt, widths[i]-3)
		if len(wrapped[i]) == 0 {
			wrapped[i] = []string{""}
		}
		if n := len(wrapped[i]); n > rowLines {
			rowLines = n
		}
	}
	h := float64(rowLines) * lh

	d.ensure(h)
	y := d.pdf.GetY()
	x := d.left
	d.setDraw(pdfBorder)
	d.pdf.SetLineWidth(0.2)
	for i, w := range widths {
		if head {
			d.setFill(pdfCodeBG)
			d.pdf.Rect(x, y, w, h, "FD")
		} else {
			d.pdf.Rect(x, y, w, h, "D")
		}
		d.setText(pdfFG)
		for j, ln := range wrapped[i] {
			d.pdf.SetXY(x+1.5, y+float64(j)*lh)
			d.pdf.CellFormat(w-3, lh, ln, "", 0, "L", false, 0, "")
		}
		x += w
	}
	d.pdf.SetY(y + h)
}

// --- text sanitising --------------------------------------------------------

// pdfFallback maps characters the embedded Go fonts have no glyph for onto
// printable stand-ins, so a transcript full of ✓ and ▶ still reads correctly.
var pdfFallback = map[rune]string{
	'✓': "[x]", '✔': "[x]", '✅': "[x]", '☑': "[x]", '🗸': "[x]",
	'✗': "[ ]", '✘': "[ ]", '❌': "[ ]", '☐': "[ ]", '❎': "[ ]",
	'▶': ">", '▸': ">", '▹': ">", '►': ">", '➜': "->", '➔': "->",
	'◀': "<", '◂': "<", '◁': "<", '◄': "<",
	'▪': "-", '▫': "-", '◦': "-", '‣': "-", '∙': "-",
	'⇒': "=>", '⇐': "<=", '⇔': "<=>", '↔': "<->", '⟶': "->", '⟵': "<-",
	'⚙': "*", '⚠': "(!)", '⎿': "|_", '⏺': "*", '✦': "*", '✱': "*",
	'⚑': "*", '⟲': "~", '╭': "+", '╰': "+", '─': "-", '│': "|", '┼': "+",
	'❗': "(!)", '❓': "(?)", '⭐': "*", '🔥': "(!)", '💡': "(i)", '📌': "*",
}

var (
	pdfGlyphOnce sync.Once
	pdfGlyphFont *sfnt.Font
	pdfGlyphBuf  sfnt.Buffer
	pdfGlyphSeen = map[rune]bool{}
)

// pdfFontHas reports whether the embedded text font can draw r. The answer is
// cached; the sfnt lookup itself is only done once per distinct rune.
func pdfFontHas(r rune) bool {
	pdfGlyphOnce.Do(func() {
		if f, err := sfnt.Parse(goregular.TTF); err == nil {
			pdfGlyphFont = f
		}
	})
	if pdfGlyphFont == nil {
		return r < 0x80
	}
	if ok, seen := pdfGlyphSeen[r]; seen {
		return ok
	}
	i, err := pdfGlyphFont.GlyphIndex(&pdfGlyphBuf, r)
	ok := err == nil && i != 0
	pdfGlyphSeen[r] = ok
	return ok
}

// sanitizePDF makes a string printable: tabs become spaces, characters the font
// covers pass through, the rest fall back to an ASCII stand-in. Emoji and other
// pictographs with no stand-in are dropped rather than printed as boxes; any
// other uncovered character becomes "?" so nothing is lost silently.
func sanitizePDF(s string) string {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 || s[i] == '\t' || s[i] == '\r' {
			ascii = false
			break
		}
	}
	if ascii {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\t':
			b.WriteString("    ")
		case r == '\r' || r == '\n':
			b.WriteByte(' ')
		case r < 0x20:
			// control characters: drop
		case pdfFontHas(r):
			b.WriteRune(r)
		default:
			if rep, ok := pdfFallback[r]; ok {
				b.WriteString(rep)
				continue
			}
			if unicode.Is(unicode.So, r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Mn, r) {
				continue // emoji, variation selectors, combining marks
			}
			b.WriteByte('?')
		}
	}
	return b.String()
}

// expandTabs turns tabs into spaces on a four-column grid, which a PDF has no
// tab stops for.
func expandTabs(s string) string {
	if !strings.Contains(s, "\t") {
		return s
	}
	var b strings.Builder
	col := 0
	for _, r := range s {
		switch r {
		case '\t':
			n := 4 - col%4
			b.WriteString(strings.Repeat(" ", n))
			col += n
		case '\n':
			b.WriteRune(r)
			col = 0
		default:
			b.WriteRune(r)
			col++
		}
	}
	return b.String()
}
