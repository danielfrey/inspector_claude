package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"inspector_claude/internal/migrate"
)

// The migration commands work on Claude Code's data directly, not on the
// session index, so they run before (and without) the transcript scan — an
// import onto a fresh machine has no transcripts yet.

// cliExport writes a project's Claude Code data to a .claude_sessions file:
// to out, or to <project name>.claude_sessions in the current directory.
func cliExport(store migrate.Store, project, out string, overwrite bool) {
	p, err := migrate.CleanPath(project)
	if err != nil {
		fail(err)
	}
	if out == "" {
		out = filepath.Base(p) + migrate.FileExt
	}
	var w io.Writer = os.Stdout
	var f *os.File
	if out != "-" {
		flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
		if overwrite {
			flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
		}
		f, err = os.OpenFile(out, flags, 0o600)
		if os.IsExist(err) {
			fail(fmt.Errorf("%s already exists (--overwrite replaces it)", out))
		}
		if err != nil {
			fail(err)
		}
		w = f
	}
	m, err := migrate.Export(store, p, "inspector_claude "+version, w)
	if f != nil {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(out)
		}
	}
	if err != nil {
		fail(err)
	}

	fmt.Fprintf(os.Stderr, "export %s\n", m.ProjectPath)
	for _, p := range m.Projects {
		fmt.Fprintf(os.Stderr, "  projects/%s  %d sessions\n", p.Dir, p.Sessions)
	}
	fmt.Fprintf(os.Stderr, "  %d files, %d prompt-history lines, %d settings entries\n", m.Files, m.History, m.Settings)
	if out != "-" {
		size := ""
		if fi, err := os.Stat(out); err == nil {
			size = fmt.Sprintf(" (%s)", humanSize(fi.Size()))
		}
		fmt.Fprintf(os.Stderr, "wrote %s%s\n", out, size)
	}
}

// cliImport restores a .claude_sessions file, optionally onto another path.
func cliImport(store migrate.Store, file, to string, opt migrate.Options) {
	var r io.Reader = os.Stdin
	if file != "-" {
		f, err := os.Open(file)
		if err != nil {
			fail(err)
		}
		defer f.Close()
		r = f
	}
	m, rep, err := migrate.Import(store, r, to, opt)
	if err != nil {
		fail(err)
	}
	fmt.Fprintf(os.Stderr, "import %s  (exported %s from %s)\n", file, m.Created.Local().Format("2006-01-02 15:04"), m.ProjectPath)
	printReport(rep, opt.DryRun, true)
}

// cliMove re-homes a project's Claude Code data from one path to another.
func cliMove(store migrate.Store, from, to string, opt migrate.Options) {
	if to == "" {
		fail(fmt.Errorf("--move needs the new path: --move <old path> --to <new path>"))
	}
	rep, err := migrate.Move(store, from, to, opt)
	if err != nil {
		fail(err)
	}
	fmt.Fprintf(os.Stderr, "move %s\n", rep.From)
	printReport(rep, opt.DryRun, false)
}

func printReport(rep *migrate.Report, dry, imported bool) {
	fmt.Fprintf(os.Stderr, "  → %s\n", rep.To)
	for _, d := range rep.Dirs {
		how := ""
		if d.Merge {
			how = "  (merged into existing)"
		}
		if d.From == d.To {
			fmt.Fprintf(os.Stderr, "  projects/%s  %d sessions%s\n", d.To, d.Sessions, how)
		} else {
			fmt.Fprintf(os.Stderr, "  projects/%s → %s  %d sessions%s\n", d.From, d.To, d.Sessions, how)
		}
	}
	c := rep.Files
	if imported {
		fmt.Fprintf(os.Stderr, "  files: %d new, %d updated, %d already there, %d conflicts  (%d with paths rewritten)\n",
			c.New, c.Updated, c.Same, len(rep.Conflicts), c.Rewritten)
	} else {
		fmt.Fprintf(os.Stderr, "  files with paths rewritten: %d\n", c.Rewritten)
	}
	verb := map[bool]string{true: "added", false: "moved"}[imported]
	fmt.Fprintf(os.Stderr, "  prompt history: %d lines %s\n", rep.History, verb)
	if len(rep.Settings) > 0 {
		fmt.Fprintf(os.Stderr, "  settings %s: %s\n", verb, strings.Join(rep.Settings, ", "))
	}
	for _, f := range rep.Conflicts {
		fmt.Fprintf(os.Stderr, "  ! kept local file, differs from archive: %s\n", f)
	}
	if len(rep.Conflicts) > 0 && imported {
		fmt.Fprintln(os.Stderr, "    (--overwrite replaces them)")
	}
	for _, n := range rep.Notes {
		fmt.Fprintf(os.Stderr, "  note: %s\n", n)
	}
	if dry {
		fmt.Fprintln(os.Stderr, "dry run: nothing was changed")
	}
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "inspector_claude:", err)
	os.Exit(1)
}
