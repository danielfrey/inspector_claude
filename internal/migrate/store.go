package migrate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Store locates Claude Code's on-disk state.
type Store struct {
	Projects string // transcripts root, normally ~/.claude/projects
	Dir      string // Claude's own directory, normally ~/.claude
	Config   string // global settings with the per-project entries, normally ~/.claude.json
}

// NewStore derives the store from the transcripts root. With the default
// root the settings live in ~/.claude.json; with any other root (as under
// CLAUDE_CONFIG_DIR) Claude Code keeps them inside its directory.
func NewStore(projectsRoot string) Store {
	projects := filepath.Clean(projectsRoot)
	dir := filepath.Dir(projects)
	cfg := filepath.Join(dir, ".claude.json")
	if home, err := os.UserHomeDir(); err == nil && dir == filepath.Join(home, ".claude") {
		cfg = filepath.Join(home, ".claude.json")
	}
	return Store{Projects: projects, Dir: dir, Config: cfg}
}

func (s Store) historyFile() string { return filepath.Join(s.Dir, "history.jsonl") }

// projectDir is one directory under projects/.
type projectDir struct {
	Name     string   // directory name, the encoded project path
	Paths    []string // project paths recorded for it, distinct, first is primary
	Sessions []string // session ids, from <id>.jsonl
}

// scanProjects lists every project directory with the paths recorded for it:
// sessions-index.json's originalPath and the first cwd of each transcript. A
// directory holding only memory has no recorded path.
func (s Store) scanProjects() ([]projectDir, error) {
	ents, err := os.ReadDir(s.Projects)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []projectDir
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		d := projectDir{Name: e.Name()}
		dir := filepath.Join(s.Projects, e.Name())
		add := func(p string) {
			if p == "" {
				return
			}
			for _, q := range d.Paths {
				if q == p {
					return
				}
			}
			d.Paths = append(d.Paths, p)
		}
		files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
		sort.Strings(files)
		for _, f := range files {
			d.Sessions = append(d.Sessions, strings.TrimSuffix(filepath.Base(f), ".jsonl"))
			add(firstCWD(f))
		}
		if raw, err := os.ReadFile(filepath.Join(dir, "sessions-index.json")); err == nil {
			var idx struct {
				OriginalPath string `json:"originalPath"`
			}
			if json.Unmarshal(raw, &idx) == nil {
				add(idx.OriginalPath)
			}
		}
		out = append(out, d)
	}
	return out, nil
}

// firstCWD returns the first cwd recorded in a transcript: the directory
// Claude was started in, from which the project directory's name derives.
func firstCWD(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"cwd"`)) {
			var e struct {
				CWD string `json:"cwd"`
			}
			if json.Unmarshal(line, &e) == nil && e.CWD != "" {
				return e.CWD
			}
		}
		if err != nil {
			return ""
		}
	}
}

// selection is everything Claude Code keeps for one project.
type selection struct {
	Path  string       // the project path as requested
	Roots []string     // its recorded spellings (more than one only where paths fold)
	Dirs  []projectDir // its own transcript directory and those of nested paths
}

// selectProject gathers a project's data: the directories of the project and
// of every path below it (subfolders, worktrees), and the spellings under
// which the path was recorded anywhere — in transcripts, in the prompt
// history, in the settings.
func (s Store) selectProject(path string) (selection, []projectDir, error) {
	all, err := s.scanProjects()
	if err != nil {
		return selection{}, nil, err
	}
	sel := selection{Path: path}
	addRoot := func(p string) {
		head, ok := underRoot(p, path)
		if !ok {
			return
		}
		for _, r := range sel.Roots {
			if r == head {
				return
			}
		}
		sel.Roots = append(sel.Roots, head)
	}
	enc, _ := EncodeProjectDir(path)
	for _, d := range all {
		// A directory without any recorded path (memory only) can only be
		// recognised by its name.
		match := len(d.Paths) == 0 && enc != "" && samePath(d.Name, enc)
		for _, p := range d.Paths {
			if _, ok := underRoot(p, path); ok {
				match = true
				addRoot(p)
			}
		}
		if match {
			sel.Dirs = append(sel.Dirs, d)
		}
	}
	for _, p := range s.historyProjects() {
		addRoot(p)
	}
	if cfg, err := s.loadConfig(); err == nil {
		for _, kv := range cfg.object("projects") {
			addRoot(kv.Key)
		}
	}
	if len(sel.Roots) == 0 {
		sel.Roots = []string{path}
	}
	sort.Strings(sel.Roots)
	return sel, all, nil
}

// primaryPath is the project path a directory belongs to: its first recorded
// path below the selection, or the project itself for a memory-only directory.
func (sel selection) primaryPath(d projectDir) string {
	for _, p := range d.Paths {
		if _, ok := underAny(p, sel.Roots); ok {
			return p
		}
	}
	return sel.Roots[0]
}

// moveTo maps a recorded path below the selection onto newRoot.
func (sel selection) moveTo(p, newRoot string) string {
	if r, ok := underAny(p, sel.Roots); ok {
		return newRoot + p[len(r):]
	}
	return p
}

// suggest names known projects that share the requested path's last element,
// for the error message when nothing was found.
func suggest(all []projectDir, path string) []string {
	base := filepath.Base(path)
	var out []string
	for _, d := range all {
		if len(d.Paths) > 0 && strings.EqualFold(filepath.Base(d.Paths[0]), base) {
			out = append(out, d.Paths[0])
		}
	}
	return out
}

func notFound(path string, all []projectDir) error {
	msg := fmt.Sprintf("no Claude Code data found for %s", path)
	if alt := suggest(all, path); len(alt) > 0 {
		msg += "\n  known projects with that name:\n    " + strings.Join(alt, "\n    ")
	}
	return errors.New(msg)
}

// --- prompt history -------------------------------------------------------

type historyLine struct {
	Project        string `json:"project"`
	Timestamp      int64  `json:"timestamp"`
	PastedContents map[string]struct {
		ContentHash string `json:"contentHash"`
	} `json:"pastedContents"`
}

// readLines splits a JSONL file into its lines, without the newlines.
func readLines(path string) ([][]byte, os.FileInfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	var lines [][]byte
	for _, l := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(l)) > 0 {
			lines = append(lines, l)
		}
	}
	return lines, fi, nil
}

func (s Store) historyProjects() []string {
	lines, _, err := readLines(s.historyFile())
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, l := range lines {
		var h historyLine
		if json.Unmarshal(l, &h) == nil && h.Project != "" && !seen[h.Project] {
			seen[h.Project] = true
			out = append(out, h.Project)
		}
	}
	return out
}

// --- ~/.claude.json -------------------------------------------------------

// object is a JSON object that keeps its keys in order and its values
// verbatim, so that a settings file Claude Code wrote comes back unchanged
// except for the entries that were meant to change.
type object []member

type member struct {
	Key string
	Val json.RawMessage
}

func parseObject(data []byte) (object, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, fmt.Errorf("not a JSON object")
	}
	var o object
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := tok.(string)
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, err
		}
		o = append(o, member{key, val})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return o, nil
}

func (o object) get(key string) (json.RawMessage, bool) {
	for _, m := range o {
		if m.Key == key {
			return m.Val, true
		}
	}
	return nil, false
}

// object returns the member key parsed as an object (nil when absent).
func (o object) object(key string) object {
	raw, ok := o.get(key)
	if !ok {
		return nil
	}
	sub, _ := parseObject(raw)
	return sub
}

// set replaces key's value in place, or appends it.
func (o *object) set(key string, val json.RawMessage) {
	for i := range *o {
		if (*o)[i].Key == key {
			(*o)[i].Val = val
			return
		}
	}
	*o = append(*o, member{key, val})
}

// rename gives the member key a new name and value, keeping its position.
func (o object) rename(key, newKey string, val json.RawMessage) {
	for i := range o {
		if o[i].Key == key {
			o[i] = member{newKey, val}
			return
		}
	}
}

func (o object) marshal() json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(m.Key)
		b.Write(k)
		b.WriteByte(':')
		b.Write(m.Val)
	}
	b.WriteByte('}')
	return b.Bytes()
}

func (s Store) loadConfig() (object, error) {
	data, err := os.ReadFile(s.Config)
	if err != nil {
		return nil, err
	}
	return parseObject(data)
}

// updateConfig applies fn to the settings file and writes the result back
// atomically, formatted as Claude Code formats it. Running Claude processes
// rewrite this file at any time, so the write is retried when the file
// changed between reading and replacing it. fn reports whether it changed
// anything; the file is left alone otherwise.
func (s Store) updateConfig(fn func(cfg object) (object, bool, error)) error {
	return updateFile(s.Config, func(data []byte) ([]byte, bool, error) {
		cfg, err := parseObject(data)
		if err != nil {
			return nil, false, fmt.Errorf("%s: %v", s.Config, err)
		}
		cfg, changed, err := fn(cfg)
		if err != nil || !changed {
			return nil, changed, err
		}
		var out bytes.Buffer
		if err := json.Indent(&out, cfg.marshal(), "", "  "); err != nil {
			return nil, false, err
		}
		if bytes.HasSuffix(data, []byte("\n")) {
			out.WriteByte('\n')
		}
		return out.Bytes(), true, nil
	})
}

// updateFile is a read-modify-write of a file that other processes may
// rewrite or append to concurrently (~/.claude.json, history.jsonl): the
// result replaces the file only if it is still what was read, else the
// update starts over.
func updateFile(path string, fn func(data []byte) ([]byte, bool, error)) error {
	for attempt := 0; ; attempt++ {
		before, err := os.Stat(path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out, changed, err := fn(data)
		if err != nil || !changed {
			return err
		}
		tmp, err := writeTemp(path, out, before.Mode().Perm())
		if err != nil {
			return err
		}
		now, err := os.Stat(path)
		if err == nil && now.Size() == before.Size() && now.ModTime().Equal(before.ModTime()) {
			if err := os.Rename(tmp, path); err != nil {
				os.Remove(tmp)
				return err
			}
			return nil
		}
		os.Remove(tmp)
		if attempt >= 4 {
			return fmt.Errorf("%s keeps changing (is claude busy?); try again", path)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// writeTemp writes data to a new temporary file beside path.
func writeTemp(path string, data []byte, perm fs.FileMode) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".inspector-*")
	if err != nil {
		return "", err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(f.Name(), perm)
	}
	if werr != nil {
		os.Remove(f.Name())
		return "", werr
	}
	return f.Name(), nil
}

// writeFile atomically replaces (or creates) path, then restores perm and
// mtime: the modification time is how `claude --resume` orders sessions, so
// a migrated session must keep it.
func writeFile(path string, data []byte, perm fs.FileMode, mtime time.Time) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := writeTemp(path, data, perm)
	if err != nil {
		return err
	}
	if !mtime.IsZero() {
		_ = os.Chtimes(tmp, mtime, mtime)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// --- running sessions -----------------------------------------------------

// liveSessions lists Claude processes still running in or below one of the
// given paths, from the registry Claude Code keeps in ~/.claude/sessions.
// Such a process holds the project's state in memory and writes it back
// under the old path, so moving data underneath it would be undone.
func (s Store) liveSessions(paths ...string) []string {
	files, _ := filepath.Glob(filepath.Join(s.Dir, "sessions", "*.json"))
	var out []string
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var reg struct {
			PID int    `json:"pid"`
			CWD string `json:"cwd"`
		}
		if json.Unmarshal(raw, &reg) != nil || reg.PID <= 0 || reg.CWD == "" {
			continue
		}
		hit := false
		for _, p := range paths {
			if _, ok := underRoot(reg.CWD, p); ok {
				hit = true
			}
		}
		if hit && processAlive(reg.PID) {
			out = append(out, fmt.Sprintf("pid %d in %s", reg.PID, reg.CWD))
		}
	}
	return out
}

func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

func checkLive(s Store, opt Options, rep *Report, paths ...string) error {
	if opt.Force {
		return nil
	}
	live := s.liveSessions(paths...)
	if len(live) == 0 {
		return nil
	}
	if opt.DryRun {
		rep.Notes = append(rep.Notes, "claude is still running in this project — quit it before the real run: "+strings.Join(live, ", "))
		return nil
	}
	return fmt.Errorf("claude is still running in this project — quit it first (or pass --force):\n  %s", strings.Join(live, "\n  "))
}

// --- file rewriting -------------------------------------------------------

// rewriteKind says how a file under a project directory is rewritten.
func rewriteKind(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jsonl":
		return "jsonl"
	case ".json":
		return "json"
	case ".md", ".txt":
		return "raw"
	}
	return ""
}

// rewriteContent maps the recorded paths in one file's content.
func rewriteContent(name string, data []byte, rw *Rewriter) []byte {
	switch rewriteKind(name) {
	case "jsonl":
		return rewriteJSONL(data, rw)
	case "json":
		return rw.JSON(data)
	case "raw":
		return rw.Raw(data)
	}
	return data
}

// rewriteJSONL maps paths line by line, leaving the api-request* lines as
// they are: those are content-addressed copies of raw API requests (looked up
// by hash), not the conversation, and must not drift from their hashes.
func rewriteJSONL(data []byte, rw *Rewriter) []byte {
	if !rw.Changes() {
		return data
	}
	var out bytes.Buffer
	out.Grow(len(data))
	for len(data) > 0 {
		line := data
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			line = data[:i+1]
		}
		data = data[len(line):]
		if isRequestLog(line) {
			out.Write(line)
		} else {
			out.Write(rw.JSON(line))
		}
	}
	return out.Bytes()
}

func isRequestLog(line []byte) bool {
	if !bytes.Contains(line, []byte(`"api-request`)) {
		return false
	}
	var e struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(line, &e)
	return strings.HasPrefix(e.Type, "api-request")
}
