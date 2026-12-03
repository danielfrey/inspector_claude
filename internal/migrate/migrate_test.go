package migrate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	proj   = "/work/rails/min_p"
	nested = "/work/rails/min_p/engine"
	twin   = "/work/rails/min_p_v3" // shares the prefix, must never be touched
	sid    = "11111111-aaaa-bbbb-cccc-000000000001"
	sid2   = "22222222-aaaa-bbbb-cccc-000000000002"
	sidV3  = "33333333-aaaa-bbbb-cccc-000000000003"
)

var oldTime = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func enc(t *testing.T, p string) string {
	t.Helper()
	e, err := EncodeProjectDir(p)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// newStore lays out a home directory the way Claude Code does.
func newStore(home string) Store {
	dir := filepath.Join(home, ".claude")
	return Store{Projects: filepath.Join(dir, "projects"), Dir: dir, Config: filepath.Join(home, ".claude.json")}
}

const requestLog = `{"type":"api-request-blob","sessionId":"` + sid + `","hash":"abc","message":{"role":"user","content":[{"type":"text","text":"Primary working directory: ` + proj + `"}]}}`

// fixture builds a store with the project, a nested project, a look-alike
// sibling and the data around them.
func fixture(t *testing.T) (Store, string) {
	home := t.TempDir()
	s := newStore(home)
	pdir := filepath.Join(s.Projects, enc(t, proj))
	memPath := filepath.Join(pdir, "memory", "notes.md")

	session := strings.Join([]string{
		`{"type":"permission-mode","permissionMode":"default","sessionId":"` + sid + `"}`,
		`{"type":"user","cwd":"` + proj + `","sessionId":"` + sid + `","slug":"brave-plan","message":{"role":"user","content":"look at ` + proj + `/app/models/user.rb and ` + twin + `/x.rb"}}`,
		`{"type":"assistant","cwd":"` + proj + `","sessionId":"` + sid + `","message":{"role":"assistant","content":[{"type":"tool_result","content":"Gemfile\n` + proj + `/Gemfile\n` + proj + `"}]}}`,
		`{"type":"file-history-snapshot","snapshot":{"trackedFileBackups":{"` + proj + `/app.rb":{"backupFileName":"f1@v1"},"` + memPath + `":{"backupFileName":"f2@v1","realParentDir":"` + filepath.Dir(memPath) + `"}}}}`,
		requestLog,
		`{"type":"ai-title","aiTitle":"Titel","sessionId":"` + sid + `"}`,
	}, "\n") + "\n"
	mustWrite(t, filepath.Join(pdir, sid+".jsonl"), session)
	mustWrite(t, filepath.Join(pdir, sid, "subagents", "agent-a1.jsonl"), `{"type":"user","cwd":"`+proj+`","isSidechain":true,"message":{"role":"user","content":"x"}}`+"\n")
	mustWrite(t, filepath.Join(pdir, sid, "subagents", "agent-a1.meta.json"), `{"agentType":"Explore","toolUseId":"tu1"}`)
	mustWrite(t, filepath.Join(pdir, "memory", "MEMORY.md"), "- Projekt liegt in „"+proj+"“, nicht in "+twin+".\n")
	mustWrite(t, memPath, "notes\n")
	mustWrite(t, filepath.Join(pdir, "sessions-index.json"), `{"version":1,"entries":[],"originalPath":"`+proj+`"}`)

	mustWrite(t, filepath.Join(s.Projects, enc(t, nested), sid2+".jsonl"), `{"type":"user","cwd":"`+nested+`","sessionId":"`+sid2+`","message":{"role":"user","content":"hi"}}`+"\n")
	mustWrite(t, filepath.Join(s.Projects, enc(t, twin), sidV3+".jsonl"), `{"type":"user","cwd":"`+twin+`","sessionId":"`+sidV3+`","message":{"role":"user","content":"v3"}}`+"\n")

	mustWrite(t, filepath.Join(s.Dir, "file-history", sid, "f1@v1"), "old content of "+proj+"/app.rb\n")
	mustWrite(t, filepath.Join(s.Dir, "file-history", sidV3, "z@v1"), "v3\n")
	mustWrite(t, filepath.Join(s.Dir, "plans", "brave-plan.md"), "# Plan for "+proj+"\n")
	mustWrite(t, filepath.Join(s.Dir, "plans", "other-plan.md"), "# other\n")
	mustWrite(t, filepath.Join(s.Dir, "paste-cache", "h1.txt"), "long paste\n")
	mustWrite(t, filepath.Join(s.Dir, "paste-cache", "h2.txt"), "other paste\n")

	mustWrite(t, s.historyFile(), strings.Join([]string{
		`{"display":"first","pastedContents":{},"timestamp":1000,"project":"/elsewhere","sessionId":"x"}`,
		`{"display":"in min_p","pastedContents":{"1":{"id":1,"type":"text","contentHash":"h1"}},"timestamp":2000,"project":"` + proj + `","sessionId":"` + sid + `"}`,
		`{"display":"in v3","pastedContents":{"1":{"id":1,"type":"text","contentHash":"h2"}},"timestamp":3000,"project":"` + twin + `","sessionId":"` + sidV3 + `"}`,
		`{"display":"in engine","pastedContents":{},"timestamp":4000,"project":"` + nested + `","sessionId":"` + sid2 + `"}`,
		`{"display":"last","pastedContents":{},"timestamp":5000,"project":"/elsewhere","sessionId":"x"}`,
	}, "\n")+"\n")

	mustWrite(t, s.Config, `{
  "numStartups": 3,
  "projects": {
    "/elsewhere": {
      "allowedTools": []
    },
    "`+proj+`": {
      "allowedTools": [
        "Bash(ls `+proj+`/tmp)"
      ],
      "lastCost": 1.8840932999999997,
      "hasTrustDialogAccepted": true
    },
    "`+twin+`": {
      "allowedTools": []
    }
  },
  "githubRepoPaths": {
    "me/min_p": [
      "`+proj+`"
    ],
    "me/v3": [
      "`+twin+`"
    ]
  },
  "zLast": true
}`)
	return s, home
}

func TestEncodeProjectDir(t *testing.T) {
	cases := map[string]string{
		"/Users/daniel/development/rails/min_p":                                                         "-Users-daniel-development-rails-min-p",
		"/Users/daniel/.rvm/gems/ruby-2.4.10@marktplatz2015/bundler/gems/xapian_db_legacy-8e21dd709f21": "-Users-daniel--rvm-gems-ruby-2-4-10-marktplatz2015-bundler-gems-xapian-db-legacy-8e21dd709f21",
		"/Users/daniel/Development/rails__new/marktplatz":                                               "-Users-daniel-Development-rails--new-marktplatz",
		"/x/Ä/😀": "-x-----", // one dash per UTF-16 unit: Ä is one, the emoji two
	}
	for in, want := range cases {
		if got := enc(t, in); got != want {
			t.Errorf("EncodeProjectDir(%q) = %q, want %q", in, got, want)
		}
	}
	if _, err := EncodeProjectDir("/" + strings.Repeat("a", 250)); err == nil {
		t.Error("over-long path should be refused")
	}
}

func TestRewriter(t *testing.T) {
	rw := NewRewriter([]Mapping{
		{"/w/app", "/n/app"},
		{"/h/.claude", "/h/.claude"}, // shield
		{"/h/.claude/projects/-w-app", "/h/.claude/projects/-n-app"},
	})
	cases := []struct{ in, want string }{
		{`"cwd":"/w/app"`, `"cwd":"/n/app"`},
		{`/w/app/lib/x.rb`, `/n/app/lib/x.rb`},
		{`/w/app_v2/x`, `/w/app_v2/x`},
		{`/w/apps`, `/w/apps`},
		{`/w/app.old/x`, `/w/app.old/x`},
		{`liegt in /w/app.`, `liegt in /n/app.`},
		{`„/w/app“`, `„/n/app“`},
		{`/x/w/app`, `/x/w/app`},
		{`file:///w/app/x`, `file:///n/app/x`},
		{`"a\n/w/app\n/w/app"`, `"a\n/n/app\n/n/app"`},
		{`"a\u001b/w/app"`, `"a\u001b/n/app"`},
		{`"a\\n/w/app"`, `"a\\n/w/app"`}, // a literal backslash and n: no escape
		{`/h/.claude/projects/-w-app/m.md`, `/h/.claude/projects/-n-app/m.md`},
		{`/h/.claude/projects/-w-app-engine/m.md`, `/h/.claude/projects/-w-app-engine/m.md`},
		{`/w/app /w/app_x /w/app`, `/n/app /w/app_x /n/app`},
	}
	for _, c := range cases {
		if got := string(rw.JSON([]byte(c.in))); got != c.want {
			t.Errorf("JSON(%s) = %s, want %s", c.in, got, c.want)
		}
	}
	// Plain text knows no escapes: "\n" there is a backslash and a letter.
	if got := string(rw.Raw([]byte(`a\n/w/app`))); got != `a\n/w/app` {
		t.Errorf("Raw treated \\n as an escape: %s", got)
	}
	in := []byte("nothing to do here")
	if out := rw.JSON(in); &out[0] != &in[0] {
		t.Error("unchanged input should be returned as is")
	}
}

func TestMove(t *testing.T) {
	s, _ := fixture(t)
	const dest = "/work/rails__new/min_p"
	histBefore := read(t, s.historyFile())

	rep, err := Move(s, proj, dest, Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Dirs) != 2 || rep.History != 2 || len(rep.Settings) != 1 {
		t.Fatalf("dry run plan: %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(s.Projects, enc(t, proj))); err != nil {
		t.Fatal("dry run moved the directory")
	}

	if _, err := Move(s, proj, dest, Options{}); err != nil {
		t.Fatal(err)
	}
	oldDir, newDir := filepath.Join(s.Projects, enc(t, proj)), filepath.Join(s.Projects, enc(t, dest))
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatal("old directory still there")
	}
	if _, err := os.Stat(filepath.Join(s.Projects, enc(t, dest+"/engine"), sid2+".jsonl")); err != nil {
		t.Fatal("nested project not moved:", err)
	}
	if _, err := os.Stat(filepath.Join(s.Projects, enc(t, twin), sidV3+".jsonl")); err != nil {
		t.Fatal("look-alike project touched:", err)
	}

	sf := filepath.Join(newDir, sid+".jsonl")
	got := read(t, sf)
	for _, want := range []string{
		`"cwd":"` + dest + `"`,
		dest + `/app/models/user.rb`,
		twin + `/x.rb`,
		`Gemfile\n` + dest + `/Gemfile\n` + dest + `"`,
		`"` + dest + `/app.rb":`,
		`"` + filepath.Join(newDir, "memory", "notes.md") + `":`,
		"\n" + requestLog + "\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("moved session lacks %s\n%s", want, got)
		}
	}
	// Left: the look-alike, and the request log that must not change.
	if strings.Count(got, proj) != 2 || !strings.Contains(got, "working directory: "+proj+`"`) {
		t.Errorf("old path left outside the request log:\n%s", got)
	}
	if fi, _ := os.Stat(sf); !fi.ModTime().Equal(oldTime) {
		t.Errorf("mtime not kept: %v", fi.ModTime())
	}
	if m := read(t, filepath.Join(newDir, "memory", "MEMORY.md")); !strings.Contains(m, "„"+dest+"“") || !strings.Contains(m, twin) {
		t.Errorf("memory: %s", m)
	}
	if idx := read(t, filepath.Join(newDir, "sessions-index.json")); !strings.Contains(idx, `"originalPath":"`+dest+`"`) {
		t.Errorf("sessions-index: %s", idx)
	}
	if sub := read(t, filepath.Join(newDir, sid, "subagents", "agent-a1.jsonl")); !strings.Contains(sub, `"cwd":"`+dest+`"`) {
		t.Errorf("subagent: %s", sub)
	}

	hist := read(t, s.historyFile())
	want := strings.NewReplacer(`"project":"`+proj+`"`, `"project":"`+dest+`"`, `"project":"`+nested+`"`, `"project":"`+dest+`/engine"`).Replace(histBefore)
	if hist != want {
		t.Errorf("history:\n%s\nwant:\n%s", hist, want)
	}

	cfg := read(t, s.Config)
	for _, want := range []string{
		`"numStartups": 3,`,
		`"/elsewhere": {`,
		`"` + dest + `": {`,
		`"Bash(ls ` + dest + `/tmp)"`,
		`"lastCost": 1.8840932999999997,`,
		`"` + twin + `": {`,
		`"me/min_p": [` + "\n      \"" + dest + `"`,
		`"me/v3": [` + "\n      \"" + twin + `"`,
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("settings lack %s:\n%s", want, cfg)
		}
	}
	if strings.Contains(cfg, `"`+proj+`"`) {
		t.Errorf("old settings key left:\n%s", cfg)
	}
	if strings.Index(cfg, `"/elsewhere"`) > strings.Index(cfg, dest) || strings.Index(cfg, dest) > strings.Index(cfg, twin) || !strings.HasSuffix(cfg, "\"zLast\": true\n}") {
		t.Errorf("settings order changed:\n%s", cfg)
	}
}

func TestMoveMergesAndRefusesClashes(t *testing.T) {
	s, _ := fixture(t)
	const dest = "/work/new/min_p"
	// claude was already started at the new place: one fresh session there.
	fresh := filepath.Join(s.Projects, enc(t, dest), "44444444-0000-0000-0000-000000000004.jsonl")
	mustWrite(t, fresh, `{"type":"user","cwd":"`+dest+`"}`+"\n")
	clash := filepath.Join(s.Projects, enc(t, dest), "memory", "MEMORY.md")
	mustWrite(t, clash, "new memory\n")

	if _, err := Move(s, proj, dest, Options{}); err == nil || !strings.Contains(err.Error(), "MEMORY.md") {
		t.Fatalf("expected a clash on MEMORY.md, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Projects, enc(t, proj), sid+".jsonl")); err != nil {
		t.Fatal("refused move changed something")
	}

	os.Remove(clash)
	rep, err := Move(s, proj, dest, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Dirs[0].Merge {
		t.Errorf("expected a merge: %+v", rep.Dirs)
	}
	for _, f := range []string{fresh, filepath.Join(s.Projects, enc(t, dest), sid+".jsonl"), clash} {
		if _, err := os.Stat(f); err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(filepath.Join(s.Projects, enc(t, proj))); !os.IsNotExist(err) {
		t.Error("emptied directory left behind")
	}
}

func TestMoveErrors(t *testing.T) {
	s, _ := fixture(t)
	if _, err := Move(s, "/work/nothing", "/x", Options{}); err == nil || !strings.Contains(err.Error(), "no Claude Code data") {
		t.Errorf("unknown project: %v", err)
	}
	if _, err := Move(s, proj, proj+"/sub", Options{}); err == nil {
		t.Error("moving into itself should be refused")
	}
}

func export(t *testing.T, s Store, p string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if _, err := Export(s, p, "test", &buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func archiveNames(t *testing.T, data []byte) []string {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
	}
	return names
}

func TestExportContents(t *testing.T) {
	s, _ := fixture(t)
	names := strings.Join(archiveNames(t, export(t, s, proj)), "\n") + "\n"
	for _, want := range []string{
		"manifest.json\n",
		"projects/" + enc(t, proj) + "/" + sid + ".jsonl\n",
		"projects/" + enc(t, proj) + "/" + sid + "/subagents/agent-a1.jsonl\n",
		"projects/" + enc(t, proj) + "/memory/MEMORY.md\n",
		"projects/" + enc(t, nested) + "/" + sid2 + ".jsonl\n",
		"file-history/" + sid + "/f1@v1\n",
		"plans/brave-plan.md\n",
		"paste-cache/h1.txt\n",
		"history.jsonl\n",
		"settings.json\n",
	} {
		if !strings.Contains(names, want) {
			t.Errorf("archive lacks %s", want)
		}
	}
	for _, not := range []string{enc(t, twin), sidV3, "other-plan", "h2.txt"} {
		if strings.Contains(names, not) {
			t.Errorf("archive holds unrelated %s", not)
		}
	}
	if !strings.HasPrefix(names, "manifest.json\n") {
		t.Error("manifest must come first")
	}
}

func TestImportElsewhere(t *testing.T) {
	src, _ := fixture(t)
	data := export(t, src, proj)

	home := t.TempDir() // the other machine: another user, another place
	s := newStore(home)
	mustWrite(t, s.Config, `{"numStartups":1,"projects":{}}`)
	mustWrite(t, s.historyFile(), `{"display":"local","pastedContents":{},"timestamp":2500,"project":"/local","sessionId":"l"}`+"\n")
	const dest = "/Users/other/code/min_p"

	_, rep, err := Import(s, bytes.NewReader(data), dest, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Conflicts) != 0 || rep.Files.New == 0 || rep.History != 2 || len(rep.Settings) != 1 {
		t.Fatalf("report: %+v", rep)
	}
	newDir := filepath.Join(s.Projects, enc(t, dest))
	sf := filepath.Join(newDir, sid+".jsonl")
	got := read(t, sf)
	for _, want := range []string{
		`"cwd":"` + dest + `"`,
		`"` + filepath.Join(newDir, "memory", "notes.md") + `":`, // other home, new dir name
		twin + `/x.rb`,
		requestLog,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("imported session lacks %s\n%s", want, got)
		}
	}
	if fi, _ := os.Stat(sf); !fi.ModTime().Equal(oldTime) {
		t.Errorf("mtime not kept: %v", fi.ModTime())
	}
	for _, f := range []string{
		filepath.Join(s.Projects, enc(t, dest+"/engine"), sid2+".jsonl"),
		filepath.Join(s.Dir, "file-history", sid, "f1@v1"),
		filepath.Join(s.Dir, "paste-cache", "h1.txt"),
	} {
		if _, err := os.Stat(f); err != nil {
			t.Error(err)
		}
	}
	if p := read(t, filepath.Join(s.Dir, "plans", "brave-plan.md")); p != "# Plan for "+dest+"\n" {
		t.Errorf("plan: %q", p)
	}
	if fh := read(t, filepath.Join(s.Dir, "file-history", sid, "f1@v1")); !strings.Contains(fh, proj) {
		t.Error("checkpoint contents must stay as they were")
	}

	hist := strings.Split(strings.TrimSpace(read(t, s.historyFile())), "\n")
	if len(hist) != 3 || !strings.Contains(hist[0], `"project":"`+dest+`"`) || !strings.Contains(hist[1], `"/local"`) || !strings.Contains(hist[2], `"project":"`+dest+`/engine"`) {
		t.Errorf("history not merged by time:\n%s", strings.Join(hist, "\n"))
	}
	cfg := read(t, s.Config)
	if !strings.Contains(cfg, `"`+dest+`": {`) || !strings.Contains(cfg, `"Bash(ls `+dest+`/tmp)"`) || !strings.Contains(cfg, `"me/min_p": [`+"\n      \""+dest+`"`) {
		t.Errorf("settings:\n%s", cfg)
	}

	// Again: nothing new, nothing lost.
	_, rep, err = Import(s, bytes.NewReader(data), dest, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Files.New != 0 || rep.Files.Updated != 0 || len(rep.Conflicts) != 0 || rep.History != 0 || len(rep.Settings) != 0 {
		t.Errorf("second import changed something: %+v", rep)
	}
	if after := strings.Split(strings.TrimSpace(read(t, s.historyFile())), "\n"); len(after) != 3 {
		t.Errorf("history grew: %d lines", len(after))
	}
}

func TestImportSamePathAndUpdates(t *testing.T) {
	src, _ := fixture(t)
	home := t.TempDir()
	s := newStore(home)
	_, rep, err := Import(s, bytes.NewReader(export(t, src, proj)), "", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.To != proj || rep.Dirs[0].To != enc(t, proj) {
		t.Errorf("default target: %+v", rep)
	}
	if !strings.Contains(strings.Join(rep.Notes, "\n"), "start claude once") {
		t.Errorf("missing settings note: %v", rep.Notes)
	}
	local := filepath.Join(s.Projects, enc(t, proj), sid+".jsonl")

	// The session went on at the source: the local copy is a prefix of the
	// new export and is brought up to date.
	srcFile := filepath.Join(src.Projects, enc(t, proj), sid+".jsonl")
	f, _ := os.OpenFile(srcFile, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"type":"user","cwd":"` + proj + `","message":{"role":"user","content":"more"}}` + "\n")
	f.Close()
	data := export(t, src, proj)
	if _, rep, err = Import(s, bytes.NewReader(data), "", Options{}); err != nil || rep.Files.Updated != 1 {
		t.Fatalf("update: %v %+v", err, rep.Files)
	}
	if !strings.Contains(read(t, local), "more") {
		t.Error("session not updated")
	}

	// Both sides diverged: the local file is kept unless --overwrite.
	mustWrite(t, local, "diverged\n")
	if _, rep, err = Import(s, bytes.NewReader(data), "", Options{}); err != nil || len(rep.Conflicts) != 1 {
		t.Fatalf("conflict: %v %+v", err, rep)
	}
	if read(t, local) != "diverged\n" {
		t.Error("local file overwritten without --overwrite")
	}
	if _, rep, err = Import(s, bytes.NewReader(data), "", Options{Overwrite: true}); err != nil || len(rep.Conflicts) != 0 {
		t.Fatalf("overwrite: %v %+v", err, rep)
	}
	if !strings.Contains(read(t, local), "more") {
		t.Error("--overwrite did not replace the file")
	}
}

func TestImportRejectsUnsafeEntries(t *testing.T) {
	m, _ := json.Marshal(Manifest{Format: manifestFormat, Version: 1, ProjectPath: "/p", Roots: []string{"/p"}, ClaudeDir: "/h/.claude", ProjectsDir: "/h/.claude/projects", Projects: []ManifestProject{{Dir: "-p"}}})
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range []struct{ name, body string }{
		{"manifest.json", string(m)},
		{"projects/-p/../../../evil", "x"},
		{"file-history/../../evil", "x"},
		{"/abs", "x"},
		{"projects/-other/s.jsonl", "x"},
		{"projects/-p/ok.jsonl", "ok\n"},
	} {
		tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(e.body))
	}
	tw.Close()
	gz.Close()

	home := t.TempDir()
	s := newStore(filepath.Join(home, "a", "b"))
	_, rep, err := Import(s, &buf, "", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if skipped := strings.Count(strings.Join(rep.Notes, "\n"), "skipped"); rep.Files.New != 1 || skipped != 4 {
		t.Errorf("report: %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(s.Projects, "-p", "ok.jsonl")); err != nil {
		t.Error(err)
	}
	filepath.Walk(home, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.Name() == "evil" {
			t.Errorf("unsafe entry written: %s", p)
		}
		return nil
	})
}

func TestRefusesWhileClaudeRuns(t *testing.T) {
	s, _ := fixture(t)
	// This test process stands in for a claude running in the project.
	reg := `{"pid":` + strconv.Itoa(os.Getpid()) + `,"cwd":"` + proj + `/app"}`
	mustWrite(t, filepath.Join(s.Dir, "sessions", "1.json"), reg)

	rep, err := Move(s, proj, "/work/x/min_p", Options{DryRun: true})
	if err != nil || !strings.Contains(strings.Join(rep.Notes, "\n"), "still running") {
		t.Fatalf("dry run should only warn: %v %v", err, rep)
	}
	if _, err := Move(s, proj, "/work/x/min_p", Options{}); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("expected refusal, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Projects, enc(t, proj))); err != nil {
		t.Fatal("refused move changed something")
	}
	if _, err := Move(s, proj, "/work/x/min_p", Options{Force: true}); err != nil {
		t.Fatalf("--force: %v", err)
	}
}
