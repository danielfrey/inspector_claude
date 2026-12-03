package migrate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Options tune Import and Move.
type Options struct {
	DryRun    bool // report what would change, change nothing
	Force     bool // proceed even though claude is running in the project
	Overwrite bool // Import: replace files and settings that differ locally
}

// Report says what an operation did — or, in a dry run, would do.
type Report struct {
	From, To  string
	Dirs      []DirMove
	Files     Counts
	Conflicts []string // files or settings left alone because they differ
	History   int      // prompt-history lines moved or added
	Settings  []string // per-project settings entries moved or added
	Notes     []string
}

// DirMove is one transcript directory and where it went.
type DirMove struct {
	From, To string
	Sessions int
	Merge    bool // To already existed; the files were added to it
}

// Counts tallies files.
type Counts struct {
	New       int // written where nothing was
	Updated   int // replaced an older local copy of the same session
	Same      int // already there, identical
	Rewritten int // content changed by path mapping
}

// Move re-homes a project's Claude Code data after the project folder was
// moved from oldPath to newPath (or before it is): the transcript
// directories of the project and of every path below it are renamed and
// merged into what may already exist there, the recorded paths in them are
// rewritten, and so are the project's prompt history lines and its entries in
// ~/.claude.json. The project folder itself is not touched.
func Move(s Store, oldPath, newPath string, opt Options) (*Report, error) {
	// The old path is matched against what was recorded, in any case, so
	// it is taken as written; that also lets a case-only rename through.
	old, err := absPath(oldPath)
	if err != nil {
		return nil, err
	}
	nw, err := CleanPath(newPath)
	if err != nil {
		return nil, err
	}
	if old == nw {
		return nil, fmt.Errorf("old and new path are the same")
	}
	if _, ok := underRoot(nw, old); ok && !samePath(old, nw) {
		return nil, fmt.Errorf("%s lies inside %s; move it in two steps", nw, old)
	}
	if _, ok := underRoot(old, nw); ok && !samePath(old, nw) {
		return nil, fmt.Errorf("%s lies inside %s; move it in two steps", old, nw)
	}

	sel, all, err := s.selectProject(old)
	if err != nil {
		return nil, err
	}
	rep := &Report{From: old, To: nw}

	ms := []Mapping{{s.Dir, s.Dir}, {s.Projects, s.Projects}}
	for _, r := range sel.Roots {
		ms = append(ms, Mapping{r, nw})
	}
	type plan struct {
		src, dst string
		merge    bool
	}
	var plans []plan
	planned := map[string]bool{}
	for _, d := range sel.Dirs {
		name, err := EncodeProjectDir(sel.moveTo(sel.primaryPath(d), nw))
		if err != nil {
			return nil, err
		}
		p := plan{src: filepath.Join(s.Projects, d.Name), dst: filepath.Join(s.Projects, name)}
		ms = append(ms, Mapping{p.src, p.dst})
		for _, rp := range d.Paths {
			if _, ok := underAny(rp, sel.Roots); !ok {
				continue
			}
			if e, err := EncodeProjectDir(rp); err == nil && e != d.Name {
				ms = append(ms, Mapping{filepath.Join(s.Projects, e), p.dst})
			}
		}
		if _, err := os.Lstat(p.dst); err == nil && !samePath(p.src, p.dst) || planned[p.dst] {
			p.merge = true
		}
		planned[p.dst] = true
		plans = append(plans, p)
		rep.Dirs = append(rep.Dirs, DirMove{From: d.Name, To: name, Sessions: len(d.Sessions), Merge: p.merge})
	}
	rw := NewRewriter(ms)

	// Refuse before touching anything if a merge would overwrite a file.
	for _, p := range plans {
		if !p.merge {
			continue
		}
		_ = filepath.WalkDir(p.src, func(path string, de fs.DirEntry, err error) error {
			if err != nil || de.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(p.src, path)
			if _, err := os.Lstat(filepath.Join(p.dst, rel)); err == nil {
				rep.Conflicts = append(rep.Conflicts, filepath.Join(filepath.Base(p.dst), rel))
			}
			return nil
		})
	}

	hist, _ := countHistory(s, sel.Roots)
	rep.History = hist
	cfgMoves := s.planSettingsMove(sel, nw, rep)
	if len(sel.Dirs) == 0 && hist == 0 && len(cfgMoves) == 0 {
		return nil, notFound(old, all)
	}
	if len(rep.Conflicts) > 0 {
		return rep, fmt.Errorf("these files exist in both places, nothing was changed:\n  %s", strings.Join(rep.Conflicts, "\n  "))
	}
	if err := checkLive(s, opt, rep, append(append([]string{}, sel.Roots...), nw)...); err != nil {
		return rep, err
	}
	if _, err := os.Stat(nw); err != nil {
		rep.Notes = append(rep.Notes, fmt.Sprintf("%s does not exist (yet): move the project folder there before resuming a session", nw))
	} else if _, err := os.Stat(old); err == nil && !samePath(old, nw) {
		rep.Notes = append(rep.Notes, fmt.Sprintf("%s still exists: only Claude's data was moved, not the project folder", old))
	}
	if opt.DryRun {
		for _, p := range plans {
			files, _ := regularFiles(p.src)
			for _, f := range files {
				if data, err := os.ReadFile(f); err == nil && !bytes.Equal(rewriteContent(f, data, rw), data) {
					rep.Files.Rewritten++
				}
			}
		}
		return rep, nil
	}

	for _, p := range plans {
		files, err := relocate(p.src, p.dst, p.merge)
		if err != nil {
			return rep, err
		}
		for _, f := range files {
			changed, err := rewriteInPlace(f, rw)
			if err != nil {
				return rep, err
			}
			if changed {
				rep.Files.Rewritten++
			}
		}
	}
	if hist > 0 {
		if err := updateFile(s.historyFile(), func(data []byte) ([]byte, bool, error) {
			out, n := mapHistory(data, sel.Roots, rw)
			return out, n > 0, nil
		}); err != nil {
			return rep, fmt.Errorf("prompt history: %v", err)
		}
	}
	if _, err := os.Stat(s.Config); err == nil {
		if err := s.updateConfig(func(cfg object) (object, bool, error) {
			before := string(cfg.marshal())
			cfg = applySettingsMove(cfg, sel, nw, rw)
			return cfg, string(cfg.marshal()) != before, nil
		}); err != nil {
			return rep, fmt.Errorf("settings: %v", err)
		}
	}
	return rep, nil
}

// relocate moves a transcript directory to dst — by renaming it, or file by
// file into an existing dst — and returns the files now under dst that came
// from src.
func relocate(src, dst string, merge bool) ([]string, error) {
	if !merge && src != dst {
		if err := os.Rename(src, dst); err != nil {
			return nil, err
		}
	}
	if !merge {
		return regularFiles(dst)
	}
	srcFiles, err := regularFiles(src)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range srcFiles {
		rel, _ := filepath.Rel(src, f)
		target := filepath.Join(dst, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return out, err
		}
		if err := os.Rename(f, target); err != nil {
			return out, err
		}
		out = append(out, target)
	}
	removeEmptyDirs(src)
	return out, nil
}

func regularFiles(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(path string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if de.Type().IsRegular() {
			out = append(out, path)
		}
		return nil
	})
	return out, err
}

// removeEmptyDirs deletes root and the directories below it, deepest first,
// as long as they are empty.
func removeEmptyDirs(root string) {
	var dirs []string
	_ = filepath.WalkDir(root, func(path string, de fs.DirEntry, err error) error {
		if err == nil && de.IsDir() {
			dirs = append(dirs, path)
		}
		return nil
	})
	sort.Sort(sort.Reverse(sort.StringSlice(dirs)))
	for _, d := range dirs {
		_ = os.Remove(d)
	}
}

// rewriteInPlace maps the paths in one file, keeping its mode and mtime.
func rewriteInPlace(path string, rw *Rewriter) (bool, error) {
	if rewriteKind(path) == "" {
		return false, nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	out := rewriteContent(path, data, rw)
	if bytes.Equal(out, data) {
		return false, nil
	}
	return true, writeFile(path, out, fi.Mode().Perm(), fi.ModTime())
}

// --- prompt history -------------------------------------------------------

func countHistory(s Store, roots []string) (int, error) {
	lines, _, err := readLines(s.historyFile())
	if err != nil {
		return 0, err
	}
	n := 0
	for _, l := range lines {
		if historyUnder(l, roots) {
			n++
		}
	}
	return n, nil
}

func historyUnder(line []byte, roots []string) bool {
	var h historyLine
	if json.Unmarshal(line, &h) != nil {
		return false
	}
	_, ok := underAny(h.Project, roots)
	return ok
}

// mapHistory rewrites the project's lines of history.jsonl in place,
// leaving every other line byte for byte as it was.
func mapHistory(data []byte, roots []string, rw *Rewriter) ([]byte, int) {
	var out bytes.Buffer
	n := 0
	for len(data) > 0 {
		line := data
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			line = data[:i+1]
		}
		data = data[len(line):]
		if historyUnder(bytes.TrimSpace(line), roots) {
			line = rw.JSON(line)
			n++
		}
		out.Write(line)
	}
	return out.Bytes(), n
}

// --- settings ---------------------------------------------------------------

// planSettingsMove lists the ~/.claude.json project entries that Move will
// rename, and notes those it has to leave because the new path already has
// its own.
func (s Store) planSettingsMove(sel selection, nw string, rep *Report) []string {
	cfg, err := s.loadConfig()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		rep.Notes = append(rep.Notes, fmt.Sprintf("settings not read: %v", err))
		return nil
	}
	projects := cfg.object("projects")
	var moves []string
	for _, m := range projects {
		if _, ok := underAny(m.Key, sel.Roots); !ok {
			continue
		}
		nk := sel.moveTo(m.Key, nw)
		if _, exists := projects.get(nk); exists {
			rep.Notes = append(rep.Notes, fmt.Sprintf("settings for %s already exist; those of %s were left as they are", nk, m.Key))
			continue
		}
		moves = append(moves, m.Key)
		rep.Settings = append(rep.Settings, nk)
	}
	return moves
}

func applySettingsMove(cfg object, sel selection, nw string, rw *Rewriter) object {
	projects := cfg.object("projects")
	for _, m := range append(object(nil), projects...) {
		if _, ok := underAny(m.Key, sel.Roots); !ok {
			continue
		}
		nk := sel.moveTo(m.Key, nw)
		if _, exists := projects.get(nk); exists {
			continue
		}
		projects.rename(m.Key, nk, rw.JSON(m.Val))
	}
	if projects != nil {
		cfg.set("projects", projects.marshal())
	}
	if repos := cfg.object("githubRepoPaths"); repos != nil {
		for i, m := range repos {
			var paths []string
			if json.Unmarshal(m.Val, &paths) != nil {
				continue
			}
			mapped := addPaths(nil, paths, func(p string) string { return sel.moveTo(p, nw) })
			if raw, err := json.Marshal(mapped); err == nil && !equalStrings(mapped, paths) {
				repos[i].Val = raw
			}
		}
		cfg.set("githubRepoPaths", repos.marshal())
	}
	return cfg
}

// addPaths appends the mapped paths to list, skipping duplicates.
func addPaths(list, paths []string, mapPath func(string) string) []string {
	out := append([]string(nil), list...)
	for _, p := range paths {
		p = mapPath(p)
		dup := false
		for _, q := range out {
			if q == p {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, p)
		}
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
