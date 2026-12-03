// inspector_claude is a terminal browser and full-text search over local
// Claude Code session transcripts (~/.claude/projects/**/*.jsonl).
//
// Interactive:  inspector_claude
// Plain CLI:    inspector_claude --list
//
//	inspector_claude --search "kamal 2.8"
//	inspector_claude --show <session-id-or-path>
//
// Migration (CLI only):
//
//	inspector_claude --export <project-path> [--out file.claude_sessions]
//	inspector_claude --import file.claude_sessions [--to <project-path>]
//	inspector_claude --move <old-project-path> --to <new-project-path>
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"inspector_claude/internal/migrate"
	"inspector_claude/internal/session"

	tea "github.com/charmbracelet/bubbletea"
)

// version is set at build time via -ldflags "-X main.version=...".
var version = "dev"

func main() {
	var (
		root       = flag.String("root", session.DefaultRoot(), "transcripts root directory")
		listFlag   = flag.Bool("list", false, "print sessions and exit (no TUI)")
		searchFlag = flag.String("search", "", "print sessions matching query and exit (no TUI)")
		showFlag   = flag.String("show", "", "print one session (by id or path) and exit (no TUI)")
		convFlag   = flag.Bool("conversation", false, "with --show: hide tool calls/results/thinking")
		htmlFlag   = flag.String("html", "", "render one session (by id or path) as HTML to stdout")
		openFlag   = flag.String("open", "", "render one session and open it in the browser, then exit")
		pdfFlag    = flag.String("pdf", "", "render one session (by id or path) as PDF")
		outFlag    = flag.String("out", "", "with --pdf: output file (\"-\" = stdout); default: temp file, opened\nwith --export: archive file (\"-\" = stdout); default: <project>.claude_sessions")
		detailFlag = flag.Int("detail", 0, "with --pdf: 0 = questions+answers, 1 = +steps, 2 = +tool calls")
		resumeFlag = flag.String("resume", "", "resume one session (by id or path) with claude, in its own directory")
		versFlag   = flag.Bool("version", false, "print version and exit")

		exportFlag = flag.String("export", "", "write all Claude Code data of one project (its path) to a .claude_sessions file")
		importFlag = flag.String("import", "", "restore a .claude_sessions file (\"-\" = stdin); --to puts the project at another path")
		moveFlag   = flag.String("move", "", "re-home a project's Claude Code data from this path to --to (the folder itself is not moved)")
		toFlag     = flag.String("to", "", "with --import: the project's path on this machine (default: as exported)\nwith --move: the project's new path")
		dryFlag    = flag.Bool("dry-run", false, "with --import/--move: show what would change, change nothing")
		overFlag   = flag.Bool("overwrite", false, "with --export: replace an existing file\nwith --import: replace local files and settings that differ")
		forceFlag  = flag.Bool("force", false, "with --import/--move: proceed even though claude is running in the project")
	)
	flag.Parse()

	if *versFlag {
		fmt.Println("inspector_claude", version)
		return
	}

	store := migrate.NewStore(*root)
	opt := migrate.Options{DryRun: *dryFlag, Force: *forceFlag, Overwrite: *overFlag}
	switch {
	case *exportFlag != "":
		cliExport(store, *exportFlag, *outFlag, *overFlag)
		return
	case *importFlag != "":
		cliImport(store, *importFlag, *toFlag, opt)
		return
	case *moveFlag != "":
		cliMove(store, *moveFlag, *toFlag, opt)
		return
	}

	sessions, err := session.Scan(*root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "inspector_claude: cannot scan %s: %v\n", *root, err)
		os.Exit(1)
	}
	if len(sessions) == 0 {
		fmt.Fprintf(os.Stderr, "inspector_claude: no transcripts found under %s\n", *root)
		os.Exit(1)
	}

	switch {
	case *resumeFlag != "":
		cliResume(sessions, *resumeFlag)
	case *pdfFlag != "":
		cliPDF(sessions, *pdfFlag, *outFlag, *detailFlag)
	case *htmlFlag != "":
		cliHTML(sessions, *htmlFlag, false)
	case *openFlag != "":
		cliHTML(sessions, *openFlag, true)
	case *showFlag != "":
		cliShow(sessions, *showFlag, *convFlag)
	case *searchFlag != "":
		cliList(filterSessions(sessions, *searchFlag), strings.ToLower(*searchFlag))
	case *listFlag:
		cliList(sessions, "")
	default:
		p := tea.NewProgram(newModel(sessions), tea.WithAltScreen())
		if _, err := p.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "inspector_claude:", err)
			os.Exit(1)
		}
	}
}

// filterSessions returns sessions whose indexed text contains q, most matches
// first. An empty q returns the input unchanged.
func filterSessions(all []session.Session, q string) []session.Session {
	ql := strings.ToLower(strings.TrimSpace(q))
	if ql == "" {
		return all
	}
	var out []session.Session
	for _, s := range all {
		if s.Matches(ql) > 0 {
			out = append(out, s)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Matches(ql) > out[j].Matches(ql)
	})
	return out
}

func cliList(sessions []session.Session, ql string) {
	for _, s := range sessions {
		date := "          "
		if !s.SortTime().IsZero() {
			date = s.SortTime().Format("2006-01-02")
		}
		extra := ""
		if ql != "" {
			extra = fmt.Sprintf("  (%d hits)", s.Matches(ql))
		}
		fmt.Printf("%s  %-3s  %-18s  %3d msg%s  %s\n", date, s.Badge(), trunc(s.Project, 18), s.MsgCount, extra, trunc(oneLine(s.Title()), 70))
		fmt.Printf("            %s\n", s.ID)
	}
}

func cliShow(sessions []session.Session, ref string, conversationOnly bool) {
	s := findSession(sessions, ref)
	if s == nil {
		fmt.Fprintf(os.Stderr, "inspector_claude: no session matching %q\n", ref)
		os.Exit(1)
	}
	entries, err := session.ReadEntries(s.Path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "inspector_claude:", err)
		os.Exit(1)
	}
	fmt.Printf("# %s\n# project: %s  branch: %s\n# %s\n\n", s.ID, s.ProjectPath, s.Branch, s.Path)
	for _, l := range lineTexts(renderEntries(entries), conversationOnly) {
		fmt.Println(l)
	}
}

// cliHTML renders a session to HTML: to stdout, or (when open) to a temp file
// opened in the default browser.
func cliHTML(sessions []session.Session, ref string, open bool) {
	s := findSession(sessions, ref)
	if s == nil {
		fmt.Fprintf(os.Stderr, "inspector_claude: no session matching %q\n", ref)
		os.Exit(1)
	}
	entries, err := session.ReadEntries(s.Path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "inspector_claude:", err)
		os.Exit(1)
	}
	if !open {
		fmt.Print(renderSessionHTML(*s, entries))
		return
	}
	path, err := writeSessionHTML(*s, entries)
	if err != nil {
		fmt.Fprintln(os.Stderr, "inspector_claude:", err)
		os.Exit(1)
	}
	if err := openInBrowser(path); err != nil {
		fmt.Fprintln(os.Stderr, "inspector_claude: wrote", path, "but could not open browser:", err)
		os.Exit(1)
	}
	fmt.Fprintln(os.Stderr, "opened", path)
}

// findSession resolves a session by full/prefix id, or by file path/basename.
func findSession(sessions []session.Session, ref string) *session.Session {
	ref = strings.TrimSpace(ref)
	base := strings.TrimSuffix(filepath.Base(ref), ".jsonl")
	for i := range sessions {
		s := &sessions[i]
		if s.ID == ref || s.Path == ref || s.ID == base {
			return s
		}
	}
	for i := range sessions {
		if strings.HasPrefix(sessions[i].ID, ref) {
			return &sessions[i]
		}
	}
	return nil
}

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 1 {
		return string(r[:n])
	}
	return string(r[:n-1]) + "…"
}

// cliPDF renders a session to PDF: to out, to stdout when out is "-", or (by
// default) to a temp file that is handed to the system's PDF viewer — from
// where it can be printed or saved.
func cliPDF(sessions []session.Session, ref, out string, detail int) {
	s := findSession(sessions, ref)
	if s == nil {
		fmt.Fprintf(os.Stderr, "inspector_claude: no session matching %q\n", ref)
		os.Exit(1)
	}
	entries, err := session.ReadEntries(s.Path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "inspector_claude:", err)
		os.Exit(1)
	}
	if detail < pdfQA || detail > pdfTech {
		fmt.Fprintf(os.Stderr, "inspector_claude: --detail must be %d..%d\n", pdfQA, pdfTech)
		os.Exit(1)
	}

	if out == "-" {
		data, err := renderSessionPDF(*s, entries, detail)
		if err != nil {
			fmt.Fprintln(os.Stderr, "inspector_claude:", err)
			os.Exit(1)
		}
		os.Stdout.Write(data)
		return
	}
	if out != "" {
		data, err := renderSessionPDF(*s, entries, detail)
		if err == nil {
			err = os.WriteFile(out, data, 0644)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "inspector_claude:", err)
			os.Exit(1)
		}
		fmt.Fprintln(os.Stderr, "wrote", out)
		return
	}

	path, err := savePDF(*s, entries, detail)
	if err != nil {
		fmt.Fprintln(os.Stderr, "inspector_claude:", err)
		os.Exit(1)
	}
	if err := openInBrowser(path); err != nil {
		fmt.Fprintln(os.Stderr, "inspector_claude: wrote", path, "but could not open it:", err)
		os.Exit(1)
	}
	fmt.Fprintln(os.Stderr, "opened", path)
}
