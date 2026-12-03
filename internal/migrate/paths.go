// Package migrate moves a project's Claude Code data — transcripts, subagent
// runs, memory, /rewind checkpoints, prompt history and per-project settings —
// to another place: into a portable .claude_sessions archive and back out of
// it (Export/Import), or along with a project folder that was moved on the
// same machine (Move).
//
// Claude Code ties all of it to the project's absolute path, in two ways: the
// transcripts live in ~/.claude/projects/<encoded path>/, and the path itself
// is written into the data (every entry's cwd, checkpoint keys, the prompt
// history's project field, the key under projects in ~/.claude.json). Moving
// a project therefore means renaming that directory and rewriting the path
// wherever it was recorded; that rewriting is what this file provides.
package migrate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxEncodedLen is the length up to which Claude Code uses the plain encoded
// path as a project directory name. Longer names are cut and suffixed with a
// hash of the path that cannot be reproduced here.
const maxEncodedLen = 200

// EncodeProjectDir returns the directory name Claude Code uses for a project
// under ~/.claude/projects: the absolute path with every character other than
// an ASCII letter or digit replaced by "-". Claude Code does this on UTF-16
// code units, so a character outside the BMP (an emoji) becomes two dashes.
func EncodeProjectDir(path string) (string, error) {
	var b strings.Builder
	for _, r := range path {
		switch {
		case r < utf8.RuneSelf && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'):
			b.WriteRune(r)
		case r > 0xFFFF:
			b.WriteString("--")
		default:
			b.WriteByte('-')
		}
	}
	if b.Len() > maxEncodedLen {
		return "", fmt.Errorf("path too long for a Claude Code project directory (%d > %d characters encoded): %s", b.Len(), maxEncodedLen, path)
	}
	return b.String(), nil
}

// foldPaths reports whether paths that differ only in case name the same
// directory here, as on the default macOS and Windows file systems. Claude
// Code records the path in whatever case the shell had it, so one project
// can show up under several spellings.
var foldPaths = runtime.GOOS == "darwin" || runtime.GOOS == "windows"

// underRoot reports whether p is root or lies below it, and returns the
// leading part of p that spells root (which differs from root in case when
// paths fold).
func underRoot(p, root string) (string, bool) {
	if len(p) < len(root) {
		return "", false
	}
	head := p[:len(root)]
	if head != root && !(foldPaths && strings.EqualFold(head, root)) {
		return "", false
	}
	if len(p) > len(root) && p[len(root)] != '/' && p[len(root)] != filepath.Separator {
		return "", false
	}
	return head, true
}

// underAny reports whether p lies at or below one of roots, and returns that
// root.
func underAny(p string, roots []string) (string, bool) {
	for _, r := range roots {
		if head, ok := underRoot(p, r); ok && head == r {
			return r, true
		}
	}
	return "", false
}

// samePath compares two paths the way the file system would.
func samePath(a, b string) bool {
	return a == b || foldPaths && strings.EqualFold(a, b)
}

// CleanPath turns a command-line path into the absolute, cleaned form Claude
// Code records, expanding a leading "~". Where paths fold, the part of it
// that exists takes the case it has on disk — the spelling a shell's tab
// completion, and so Claude Code, will use. Symlinks are not resolved: the
// path may already be gone (Move), and Claude Code keeps the spelling the
// shell used.
func CleanPath(p string) (string, error) {
	abs, err := absPath(p)
	if err != nil {
		return "", err
	}
	return diskCase(abs), nil
}

// absPath is CleanPath without the case adjustment.
func absPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", fmt.Errorf("empty path")
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, p[1:])
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if abs == filepath.Dir(abs) {
		return "", fmt.Errorf("refusing to use the file system root as a project path")
	}
	return abs, nil
}

// diskCase gives each existing component of an absolute path the case it has
// on disk, where paths fold; the rest stays as written.
func diskCase(abs string) string {
	if !foldPaths {
		return abs
	}
	vol := filepath.VolumeName(abs)
	parts := strings.Split(strings.TrimPrefix(abs[len(vol):], string(filepath.Separator)), string(filepath.Separator))
	out := vol + string(filepath.Separator)
	for i, part := range parts {
		ents, err := os.ReadDir(out)
		if err != nil {
			return filepath.Join(append([]string{out}, parts[i:]...)...)
		}
		name := ""
		for _, e := range ents {
			if e.Name() == part {
				name = part
				break
			}
			if name == "" && strings.EqualFold(e.Name(), part) {
				name = e.Name()
			}
		}
		if name == "" {
			return filepath.Join(append([]string{out}, parts[i:]...)...)
		}
		out = filepath.Join(out, name)
	}
	return out
}

// Mapping replaces the path Old (and everything below it) by New.
type Mapping struct{ Old, New string }

// Rewriter replaces recorded paths in transcript and settings text. A path
// is only replaced where it stands on its own — not as the start of a longer
// name (/x/app must not touch /x/app_v2) nor inside one — and the longest
// matching path wins, so a mapping can shield a more specific path from a
// broader one (Old == New is a valid, protective mapping).
type Rewriter struct {
	raw, js []pair
	changes bool
}

type pair struct {
	old, new []byte
	same     bool
}

// NewRewriter builds a Rewriter from mappings; duplicates are dropped.
func NewRewriter(ms []Mapping) *Rewriter {
	seen := map[string]bool{}
	var uniq []Mapping
	for _, m := range ms {
		if m.Old == "" || seen[m.Old] {
			continue
		}
		seen[m.Old] = true
		uniq = append(uniq, m)
	}
	sort.SliceStable(uniq, func(i, j int) bool { return len(uniq[i].Old) > len(uniq[j].Old) })
	r := &Rewriter{}
	for _, m := range uniq {
		same := m.Old == m.New
		r.changes = r.changes || !same
		r.raw = append(r.raw, pair{[]byte(m.Old), []byte(m.New), same})
		r.js = append(r.js, pair{jsonEscape(m.Old), jsonEscape(m.New), same})
	}
	return r
}

// Changes reports whether the rewriter can change anything at all.
func (r *Rewriter) Changes() bool { return r != nil && r.changes }

// Raw rewrites plain text (markdown, tool output). It returns b itself when
// nothing changed.
func (r *Rewriter) Raw(b []byte) []byte {
	if !r.Changes() {
		return b
	}
	return replace(b, r.raw, false)
}

// JSON rewrites JSON text, matching paths in their escaped form.
func (r *Rewriter) JSON(b []byte) []byte {
	if !r.Changes() {
		return b
	}
	return replace(b, r.js, true)
}

// Path maps a single path, or returns it unchanged.
func (r *Rewriter) Path(p string) string {
	return string(r.Raw([]byte(p)))
}

func jsonEscape(s string) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	out := bytes.TrimSpace(buf.Bytes())
	return out[1 : len(out)-1]
}

// replace performs the single-pass, longest-match-first substitution. next
// caches each pair's next occurrence so that a long text with many matches
// is still scanned in linear time per pair.
func replace(b []byte, ps []pair, inJSON bool) []byte {
	next := make([]int, len(ps))
	found := false
	for k, p := range ps {
		next[k] = bytes.Index(b, p.old)
		if next[k] >= 0 && !p.same {
			found = true
		}
	}
	if !found {
		return b
	}
	var out bytes.Buffer
	out.Grow(len(b) + len(b)/16)
	changed := false
	i := 0
	for {
		best := -1
		for k := range ps {
			if next[k] >= 0 && next[k] < i {
				next[k] = indexFrom(b, ps[k].old, i)
			}
			if next[k] < 0 {
				continue
			}
			if best < 0 || next[k] < next[best] || next[k] == next[best] && len(ps[k].old) > len(ps[best].old) {
				best = k
			}
		}
		if best < 0 {
			break
		}
		j, p := next[best], ps[best]
		if !standsAlone(b, j, j+len(p.old), inJSON) {
			// Not a path here; a shorter pair may still match at j.
			next[best] = indexFrom(b, p.old, j+1)
			continue
		}
		out.Write(b[i:j])
		out.Write(p.new)
		changed = changed || !p.same
		i = j + len(p.old)
	}
	if !changed {
		return b
	}
	out.Write(b[i:])
	return out.Bytes()
}

func indexFrom(b, sub []byte, from int) int {
	if from > len(b) {
		return -1
	}
	j := bytes.Index(b[from:], sub)
	if j < 0 {
		return -1
	}
	return j + from
}

// nameRune reports whether r can continue a file name, so that a path
// directly next to it is part of a longer name, not a path of its own.
func nameRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_-~@+.%", r)
}

// standsAlone reports whether b[start:end] is a whole path rather than part
// of a longer name. After it may come a separator, punctuation, a quote, the
// end — or a sentence's full stop; before it anything but a name character,
// where in JSON an escape such as \n counts as a separator, not as "n".
func standsAlone(b []byte, start, end int, inJSON bool) bool {
	if end < len(b) {
		r, size := utf8.DecodeRune(b[end:])
		if r == '.' {
			if end+size < len(b) {
				if r2, _ := utf8.DecodeRune(b[end+size:]); nameRune(r2) {
					return false
				}
			}
		} else if nameRune(r) {
			return false
		}
	}
	if start == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRune(b[:start])
	if !nameRune(r) {
		return true
	}
	return inJSON && afterEscape(b[:start])
}

// afterEscape reports whether b ends in a JSON escape sequence (\n, \t, \r,
// \b, \f or \uXXXX), such as the newline between two paths in tool output.
func afterEscape(b []byte) bool {
	n := len(b)
	if n >= 2 && strings.IndexByte("ntrbf", b[n-1]) >= 0 && oddBackslashes(b[:n-1]) {
		return true
	}
	if n >= 6 && b[n-5] == 'u' && isHex(b[n-4:]) && oddBackslashes(b[:n-5]) {
		return true
	}
	return false
}

func oddBackslashes(b []byte) bool {
	n := 0
	for i := len(b) - 1; i >= 0 && b[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

func isHex(b []byte) bool {
	for _, c := range b {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}
