package migrate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// A .claude_sessions file is a gzip-compressed tar archive:
//
//	manifest.json             what it holds and where it came from (first entry)
//	projects/<dir>/...        transcript directories: sessions, subagents, tool results, memory
//	file-history/<session>/   /rewind checkpoints of those sessions
//	todos/<session>-*.json    todo lists (older Claude Code versions)
//	plans/<slug>.md           plans the sessions wrote
//	paste-cache/<hash>.txt    long pastes the prompt history refers to
//	history.jsonl             the project's prompt-history lines (arrow-up recall)
//	settings.json             the project's entries from ~/.claude.json
//
// Everything is stored as it was on the source machine; paths are mapped on
// import, so one archive can be restored anywhere.

// FileExt is the extension of an export archive.
const FileExt = ".claude_sessions"

const (
	manifestFormat  = "inspector_claude/claude_sessions"
	manifestVersion = 1
)

// Manifest describes an archive.
type Manifest struct {
	Format      string            `json:"format"`
	Version     int               `json:"version"`
	Created     time.Time         `json:"created"`
	Tool        string            `json:"tool,omitempty"`
	ProjectPath string            `json:"projectPath"`
	Roots       []string          `json:"roots"`
	ClaudeDir   string            `json:"claudeDir"`
	ProjectsDir string            `json:"projectsDir"`
	Projects    []ManifestProject `json:"projects"`
	Sessions    int               `json:"sessions"`
	Files       int               `json:"files"`
	History     int               `json:"historyLines"`
	Settings    int               `json:"settingsEntries"`
}

// ManifestProject is one transcript directory in the archive.
type ManifestProject struct {
	Dir      string `json:"dir"`
	Path     string `json:"path,omitempty"`
	Sessions int    `json:"sessions"`
}

// archiveSettings is settings.json inside the archive.
type archiveSettings struct {
	Projects        json.RawMessage     `json:"projects,omitempty"`
	GithubRepoPaths map[string][]string `json:"githubRepoPaths,omitempty"`
}

type exportFile struct {
	name string // archive name, slash-separated
	src  string // file on disk
}

// Export writes everything Claude Code keeps for the project at projectPath
// (and for paths below it) to w as a .claude_sessions archive.
func Export(s Store, projectPath, tool string, w io.Writer) (*Manifest, error) {
	p, err := CleanPath(projectPath)
	if err != nil {
		return nil, err
	}
	sel, all, err := s.selectProject(p)
	if err != nil {
		return nil, err
	}
	m := &Manifest{
		Format: manifestFormat, Version: manifestVersion, Created: time.Now().UTC().Truncate(time.Second),
		Tool: tool, ProjectPath: p, Roots: sel.Roots, ClaudeDir: s.Dir, ProjectsDir: s.Projects,
	}

	var files []exportFile
	addTree := func(prefix, dir string) {
		_ = filepath.WalkDir(dir, func(f string, de fs.DirEntry, err error) error {
			if err != nil || !de.Type().IsRegular() {
				return nil
			}
			rel, _ := filepath.Rel(dir, f)
			files = append(files, exportFile{prefix + "/" + filepath.ToSlash(rel), f})
			return nil
		})
	}
	var sessions []string
	slugs := map[string]bool{}
	for _, d := range sel.Dirs {
		mp := ManifestProject{Dir: d.Name, Sessions: len(d.Sessions)}
		if len(d.Paths) > 0 {
			mp.Path = sel.primaryPath(d)
		}
		m.Projects = append(m.Projects, mp)
		addTree("projects/"+d.Name, filepath.Join(s.Projects, d.Name))
		for _, id := range d.Sessions {
			sessions = append(sessions, id)
			planSlugs(filepath.Join(s.Projects, d.Name, id+".jsonl"), slugs)
		}
	}
	m.Sessions = len(sessions)
	for _, id := range sessions {
		addTree("file-history/"+id, filepath.Join(s.Dir, "file-history", id))
		todos, _ := filepath.Glob(filepath.Join(s.Dir, "todos", id+"-*.json"))
		for _, t := range todos {
			files = append(files, exportFile{"todos/" + filepath.Base(t), t})
		}
	}
	for _, slug := range sortedSet(slugs) {
		f := filepath.Join(s.Dir, "plans", slug+".md")
		if fi, err := os.Stat(f); err == nil && fi.Mode().IsRegular() {
			files = append(files, exportFile{"plans/" + slug + ".md", f})
		}
	}

	var history bytes.Buffer
	if lines, _, err := readLines(s.historyFile()); err == nil {
		pastes := map[string]bool{}
		for _, l := range lines {
			var h historyLine
			if json.Unmarshal(l, &h) != nil {
				continue
			}
			if _, ok := underAny(h.Project, sel.Roots); !ok {
				continue
			}
			history.Write(l)
			history.WriteByte('\n')
			m.History++
			for _, pc := range h.PastedContents {
				if pc.ContentHash != "" && !strings.ContainsAny(pc.ContentHash, `/\.`) {
					pastes[pc.ContentHash] = true
				}
			}
		}
		for _, h := range sortedSet(pastes) {
			f := filepath.Join(s.Dir, "paste-cache", h+".txt")
			if _, err := os.Stat(f); err == nil {
				files = append(files, exportFile{"paste-cache/" + h + ".txt", f})
			}
		}
	}

	var settings []byte
	if cfg, err := s.loadConfig(); err == nil {
		var as archiveSettings
		var projects object
		for _, mb := range cfg.object("projects") {
			if _, ok := underAny(mb.Key, sel.Roots); ok {
				projects = append(projects, mb)
			}
		}
		if len(projects) > 0 {
			as.Projects = projects.marshal()
			m.Settings = len(projects)
		}
		for _, mb := range cfg.object("githubRepoPaths") {
			var paths []string
			if json.Unmarshal(mb.Val, &paths) != nil {
				continue
			}
			for _, q := range paths {
				if _, ok := underAny(q, sel.Roots); ok {
					if as.GithubRepoPaths == nil {
						as.GithubRepoPaths = map[string][]string{}
					}
					as.GithubRepoPaths[mb.Key] = append(as.GithubRepoPaths[mb.Key], q)
				}
			}
		}
		if as.Projects != nil || as.GithubRepoPaths != nil {
			var out bytes.Buffer
			raw, _ := json.Marshal(as)
			_ = json.Indent(&out, raw, "", "  ")
			settings = out.Bytes()
		}
	}

	if len(sel.Dirs) == 0 && m.History == 0 && m.Settings == 0 {
		return nil, notFound(p, all)
	}
	m.Files = len(files)

	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	now := time.Now()
	manifest, _ := json.MarshalIndent(m, "", "  ")
	if err := writeEntry(tw, "manifest.json", manifest, 0o600, now); err != nil {
		return nil, err
	}
	for _, f := range files {
		fi, err := os.Stat(f.src)
		if err != nil {
			continue // vanished while exporting
		}
		hdr := &tar.Header{Name: f.name, Mode: int64(fi.Mode().Perm()), Size: fi.Size(), ModTime: fi.ModTime(), Typeflag: tar.TypeReg}
		src, err := os.Open(f.src)
		if err != nil {
			return nil, err
		}
		// A transcript can grow while it is read; copy exactly the size
		// the header announced.
		if err := tw.WriteHeader(hdr); err != nil {
			src.Close()
			return nil, err
		}
		_, err = io.CopyN(tw, src, fi.Size())
		src.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %v", f.src, err)
		}
	}
	if history.Len() > 0 {
		if err := writeEntry(tw, "history.jsonl", history.Bytes(), 0o600, now); err != nil {
			return nil, err
		}
	}
	if settings != nil {
		if err := writeEntry(tw, "settings.json", settings, 0o600, now); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return m, nil
}

func writeEntry(tw *tar.Writer, name string, data []byte, perm fs.FileMode, mtime time.Time) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: int64(perm), Size: int64(len(data)), ModTime: mtime, Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

// planSlugs collects the plan names a session recorded in its entries'
// top-level "slug" field.
func planSlugs(path string, into map[string]bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, l := range bytes.Split(data, []byte("\n")) {
		if !bytes.Contains(l, []byte(`"slug":"`)) {
			continue
		}
		var e struct {
			Slug string `json:"slug"`
		}
		if json.Unmarshal(l, &e) == nil && e.Slug != "" && !strings.ContainsAny(e.Slug, `/\`) && !strings.HasPrefix(e.Slug, ".") {
			into[e.Slug] = true
		}
	}
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func readManifest(tr *tar.Reader) (*Manifest, error) {
	hdr, err := tr.Next()
	if err != nil || hdr.Name != "manifest.json" {
		return nil, fmt.Errorf("not a %s archive (no manifest)", FileExt)
	}
	var m Manifest
	if err := json.NewDecoder(io.LimitReader(tr, 16<<20)).Decode(&m); err != nil {
		return nil, fmt.Errorf("bad manifest: %v", err)
	}
	if m.Format != manifestFormat {
		return nil, fmt.Errorf("not a %s archive (format %q)", FileExt, m.Format)
	}
	if m.Version > manifestVersion {
		return nil, fmt.Errorf("archive version %d is newer than this inspector_claude understands (%d); update it", m.Version, manifestVersion)
	}
	if m.ProjectPath == "" || len(m.Roots) == 0 {
		return nil, fmt.Errorf("bad manifest: no project path")
	}
	return &m, nil
}

// Import restores a .claude_sessions archive into the store. The project
// lands at to (its original path when to is empty): transcript directories
// are named for it and every recorded path is mapped onto it, as is the path
// of Claude's own directory if that differs from the source machine.
//
// Existing data is never lost. A file already present is kept unless the
// archive's copy is the same session grown further (then it is updated) or
// opt.Overwrite is set; prompt history is merged without duplicates, and an
// existing settings entry for the path wins unless opt.Overwrite is set.
// Importing the same archive twice therefore changes nothing the second time.
func Import(s Store, r io.Reader, to string, opt Options) (*Manifest, *Report, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, nil, fmt.Errorf("not a %s archive: %v", FileExt, err)
	}
	tr := tar.NewReader(gz)
	m, err := readManifest(tr)
	if err != nil {
		return nil, nil, err
	}
	dest := m.ProjectPath
	if to != "" {
		if dest, err = CleanPath(to); err != nil {
			return m, nil, err
		}
	}
	rep := &Report{From: m.ProjectPath, To: dest}
	sel := selection{Path: m.ProjectPath, Roots: m.Roots}

	ms := []Mapping{{m.ClaudeDir, s.Dir}, {m.ProjectsDir, s.Projects}}
	for _, r := range m.Roots {
		ms = append(ms, Mapping{r, dest})
	}
	dirNames := map[string]string{}
	for _, mp := range m.Projects {
		if !validName(mp.Dir) || strings.Contains(mp.Dir, "/") {
			return m, nil, fmt.Errorf("bad manifest: project directory %q", mp.Dir)
		}
		name := mp.Dir
		if moved := sel.moveTo(orDefault(mp.Path, m.ProjectPath), dest); moved != orDefault(mp.Path, m.ProjectPath) {
			if name, err = EncodeProjectDir(moved); err != nil {
				return m, nil, err
			}
		}
		dirNames[mp.Dir] = name
		ms = append(ms, Mapping{m.ProjectsDir + "/" + mp.Dir, filepath.Join(s.Projects, name)})
		dm := DirMove{From: mp.Dir, To: name, Sessions: mp.Sessions}
		if _, err := os.Stat(filepath.Join(s.Projects, name)); err == nil {
			dm.Merge = true
		}
		rep.Dirs = append(rep.Dirs, dm)
	}
	rw := NewRewriter(ms)
	if err := checkLive(s, opt, rep, dest); err != nil {
		return m, rep, err
	}

	var history []byte
	var settings *archiveSettings
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return m, rep, fmt.Errorf("archive damaged: %v", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := hdr.Name
		if !validName(name) {
			rep.Notes = append(rep.Notes, "skipped unsafe archive entry "+name)
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return m, rep, fmt.Errorf("archive damaged: %v", err)
		}
		top, rest, _ := strings.Cut(name, "/")
		var target string
		rewrite, transcript := false, false
		switch top {
		case "projects":
			dir, sub, ok := strings.Cut(rest, "/")
			newDir, known := dirNames[dir]
			if !ok || !known {
				rep.Notes = append(rep.Notes, "skipped unexpected archive entry "+name)
				continue
			}
			target = filepath.Join(s.Projects, newDir, filepath.FromSlash(sub))
			rewrite = true
			transcript = path.Ext(sub) == ".jsonl"
		case "plans":
			target = filepath.Join(s.Dir, top, filepath.FromSlash(rest))
			rewrite = true
		case "file-history", "todos", "paste-cache":
			target = filepath.Join(s.Dir, top, filepath.FromSlash(rest))
		case "history.jsonl":
			history = data
			continue
		case "settings.json":
			settings = &archiveSettings{}
			if err := json.Unmarshal(data, settings); err != nil {
				return m, rep, fmt.Errorf("archive settings: %v", err)
			}
			continue
		default:
			rep.Notes = append(rep.Notes, "skipped unknown archive entry "+name)
			continue
		}
		if rewrite {
			if out := rewriteContent(name, data, rw); !bytes.Equal(out, data) {
				data = out
				rep.Files.Rewritten++
			}
		}
		if err := place(target, data, fs.FileMode(hdr.Mode).Perm(), hdr.ModTime, transcript, opt, rep); err != nil {
			return m, rep, err
		}
	}

	if len(history) > 0 {
		if err := mergeHistory(s, history, rw, opt.DryRun, rep); err != nil {
			return m, rep, fmt.Errorf("prompt history: %v", err)
		}
	}
	if settings != nil {
		if err := mergeSettings(s, settings, sel, dest, rw, opt, rep); err != nil {
			return m, rep, fmt.Errorf("settings: %v", err)
		}
	}
	if _, err := os.Stat(dest); err != nil {
		rep.Notes = append(rep.Notes, fmt.Sprintf("%s does not exist (yet): put the project there before resuming a session", dest))
	}
	return m, rep, nil
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// validName accepts a relative, clean, slash-separated archive path that
// stays inside the directory it is extracted to.
func validName(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, `\`) || strings.Contains(name, ":") {
		return false
	}
	if path.Clean(name) != name {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." || part == "." || part == "" {
			return false
		}
	}
	return true
}

// place writes one imported file, never discarding local data silently.
func place(target string, data []byte, perm fs.FileMode, mtime time.Time, transcript bool, opt Options, rep *Report) error {
	if perm == 0 {
		perm = 0o600
	}
	existing, err := os.ReadFile(target)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		rep.Files.New++
	case err != nil:
		return err
	case bytes.Equal(existing, data):
		rep.Files.Same++
		return nil
	case transcript && bytes.HasPrefix(data, existing):
		// The same session, continued on the source machine since.
		rep.Files.Updated++
	case transcript && bytes.HasPrefix(existing, data):
		// The local copy is the further one.
		rep.Files.Same++
		return nil
	case opt.Overwrite:
		rep.Files.Updated++
	default:
		rep.Conflicts = append(rep.Conflicts, target)
		return nil
	}
	if opt.DryRun {
		return nil
	}
	return writeFile(target, data, perm, mtime)
}

// mergeHistory adds the archive's prompt-history lines that are not there
// yet, each placed by its timestamp among the existing lines.
func mergeHistory(s Store, archived []byte, rw *Rewriter, dry bool, rep *Report) error {
	hf := s.historyFile()
	if _, err := os.Stat(hf); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(s.Dir, 0o700); err != nil {
			return err
		}
		if !dry {
			if err := os.WriteFile(hf, nil, 0o600); err != nil {
				return err
			}
		}
	}
	merge := func(data []byte) ([]byte, int) {
		have := map[string]bool{}
		var existing [][]byte
		for _, l := range bytes.Split(data, []byte("\n")) {
			if len(bytes.TrimSpace(l)) > 0 {
				existing = append(existing, l)
				have[string(l)] = true
			}
		}
		var add [][]byte
		for _, l := range bytes.Split(archived, []byte("\n")) {
			if len(bytes.TrimSpace(l)) == 0 {
				continue
			}
			l = rw.JSON(l)
			if !have[string(l)] {
				have[string(l)] = true
				add = append(add, l)
			}
		}
		if len(add) == 0 {
			return data, 0
		}
		sort.SliceStable(add, func(i, j int) bool { return lineTime(add[i]) < lineTime(add[j]) })
		var out bytes.Buffer
		j := 0
		for _, l := range existing {
			t := lineTime(l)
			for j < len(add) && t > 0 && lineTime(add[j]) < t {
				out.Write(add[j])
				out.WriteByte('\n')
				j++
			}
			out.Write(l)
			out.WriteByte('\n')
		}
		for ; j < len(add); j++ {
			out.Write(add[j])
			out.WriteByte('\n')
		}
		return out.Bytes(), len(add)
	}
	if dry {
		data, _ := os.ReadFile(hf)
		_, rep.History = merge(data)
		return nil
	}
	return updateFile(hf, func(data []byte) ([]byte, bool, error) {
		out, n := merge(data)
		rep.History = n
		return out, n > 0, nil
	})
}

func lineTime(l []byte) int64 {
	var h historyLine
	_ = json.Unmarshal(l, &h)
	return h.Timestamp
}

// mergeSettings adds the project's ~/.claude.json entries under their new
// paths. Without a settings file (claude never ran here) there is nothing to
// merge into; importing again after the first start picks them up.
func mergeSettings(s Store, as *archiveSettings, sel selection, dest string, rw *Rewriter, opt Options, rep *Report) error {
	if _, err := os.Stat(s.Config); errors.Is(err, fs.ErrNotExist) {
		rep.Notes = append(rep.Notes, fmt.Sprintf("%s does not exist yet: start claude once, then import again to bring over the project's settings", s.Config))
		return nil
	}
	apply := func(cfg object) (object, bool) {
		changed := false
		projects := cfg.object("projects")
		if as.Projects != nil {
			archived, _ := parseObject(as.Projects)
			for _, mb := range archived {
				nk := sel.moveTo(mb.Key, dest)
				if _, exists := projects.get(nk); exists && !opt.Overwrite {
					rep.Notes = append(rep.Notes, fmt.Sprintf("settings for %s already exist and were kept (--overwrite replaces them)", nk))
					continue
				}
				projects.set(nk, rw.JSON(mb.Val))
				rep.Settings = append(rep.Settings, nk)
				changed = true
			}
			if changed {
				cfg.set("projects", projects.marshal())
			}
		}
		if len(as.GithubRepoPaths) > 0 {
			repos := cfg.object("githubRepoPaths")
			reposChanged := false
			for _, repo := range sortedKeys(as.GithubRepoPaths) {
				var have []string
				if raw, ok := repos.get(repo); ok {
					_ = json.Unmarshal(raw, &have)
				}
				merged := addPaths(have, as.GithubRepoPaths[repo], func(p string) string { return sel.moveTo(p, dest) })
				if !equalStrings(merged, have) {
					raw, _ := json.Marshal(merged)
					repos.set(repo, raw)
					reposChanged = true
				}
			}
			if reposChanged {
				cfg.set("githubRepoPaths", repos.marshal())
				changed = true
			}
		}
		return cfg, changed
	}
	if opt.DryRun {
		cfg, err := s.loadConfig()
		if err != nil {
			return err
		}
		apply(cfg)
		return nil
	}
	return s.updateConfig(func(cfg object) (object, bool, error) {
		rep.Settings, rep.Notes = rep.Settings[:0], dropSettingsNotes(rep.Notes)
		cfg, changed := apply(cfg)
		return cfg, changed, nil
	})
}

// dropSettingsNotes forgets the notes of an earlier attempt of a retried
// settings update, so they are not reported twice.
func dropSettingsNotes(notes []string) []string {
	out := notes[:0]
	for _, n := range notes {
		if !strings.HasPrefix(n, "settings for ") {
			out = append(out, n)
		}
	}
	return out
}

func sortedKeys(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
