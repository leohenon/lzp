package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jesseduffield/gocui"
)

func writeSession(t *testing.T, path, cwd, id string, lines ...string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	header := fmt.Sprintf(`{"type":"session","version":3,"id":%q,"cwd":%q}`, id, cwd)
	if err := os.WriteFile(path, []byte(strings.Join(append([]string{header}, lines...), "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverAndScan(t *testing.T) {
	root := t.TempDir()
	older, newer := filepath.Join(root, "--a--", "old.jsonl"), filepath.Join(root, "new.jsonl")
	writeSession(t, older, "/work/alpha", "old")
	os.Chtimes(older, time.Unix(1, 0), time.Unix(1, 0))
	writeSession(t, newer, "/work/beta", "new",
		`{"type":"session_info","name":"Old name"}`, `not json`,
		`{"type":"message","message":{"role":"toolResult","content":[{"type":"text","text":"\"role\":\"user\" noise"}]}}`,
		`{"type":"message","message":{"role":"user","content":[{"type":"image","data":"x"},{"type":"text","text":"Fix\n café\u001b[31m"}]}}`,
		`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"Done"}]}}`,
		`{"type":"session_info","name":"New name"}`)
	os.WriteFile(filepath.Join(root, "bad.jsonl"), []byte("{}\n"), 0o644)

	found := discover(root)
	if len(found) != 2 || found[0].id != "new" || found[1].cwd != "/work/alpha" {
		t.Fatalf("discover = %+v", found)
	}
	var got []string
	name := scan(newer, func(role, text string) bool { got = append(got, role+":"+clean(text)); return true })
	if name != "New name" || strings.Join(got, "|") != "user:Fix\n café[31m|assistant:Done" {
		t.Fatalf("scan = %q %q", name, got)
	}
	if !matches("CAFÉ fix", "Fix café") || matches("fix missing", "Fix café") {
		t.Fatal("matches should require every word, ignoring case")
	}
}

func TestSessionsDirPrecedence(t *testing.T) {
	agent := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", agent)
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	if got := sessionsDir(); got != filepath.Join(agent, "sessions") {
		t.Fatal(got)
	}
	os.WriteFile(filepath.Join(agent, "settings.json"), []byte(`{"sessionDir":"/custom"}`), 0o644)
	if got := sessionsDir(); got != "/custom" {
		t.Fatal(got)
	}
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "/override")
	if got := sessionsDir(); got != "/override" {
		t.Fatal(got)
	}
}

func TestTheme(t *testing.T) {
	file := filepath.Join(t.TempDir(), "theme.json")
	if theme, err := loadTheme(file); err != nil || theme["running"].sgr != "\x1b[0;32m" || theme["activeBorder"].attr != gocui.ColorGreen|gocui.AttrBold {
		t.Fatalf("without a file the theme is the terminal's colours: %+v %v", theme, err)
	}
	os.WriteFile(file, []byte(`{"activeBorder": "#ffc799 bold", "waiting": "brightred"}`), 0o644)
	theme, err := loadTheme(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := theme["activeBorder"]; got.attr != gocui.NewRGBColor(0xff, 0xc7, 0x99)|gocui.AttrBold || got.sgr != "\x1b[0;38;2;255;199;153;1m" {
		t.Errorf("activeBorder = %+v", got)
	}
	if theme["waiting"].sgr != "\x1b[0;91m" || theme["project"].sgr != "\x1b[0;36m" {
		t.Errorf("waiting = %q, untouched project = %q", theme["waiting"].sgr, theme["project"].sgr)
	}
	for _, bad := range []string{`{"border": "red"}`, `{"age": "#12345"}`, `{"age": "mauve"}`, `not json`} {
		os.WriteFile(file, []byte(bad), 0o644)
		if _, err := loadTheme(file); err == nil {
			t.Errorf("%s should be rejected", bad)
		}
	}
}

func TestResumeFromShellHandsThePaneToPi(t *testing.T) {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "pi"), []byte("#!/bin/sh\n"), 0o755)
	t.Setenv("PATH", bin)
	a := &app{}
	if err := a.resume(&session{cwd: filepath.Join(bin, "gone")}); err == nil || a.done {
		t.Errorf("a missing project directory should be reported, not acted on: %v", err)
	}
	if err := a.resume(&session{cwd: bin}); err != nil || !a.done || a.launch == nil {
		t.Errorf("from a shell, lzp should leave and become Pi: err=%v done=%v", err, a.done)
	}
	t.Setenv("PATH", t.TempDir())
	if err := (&app{}).resume(&session{cwd: bin}); err == nil {
		t.Error("Pi missing from PATH should be reported")
	}
}

func TestListing(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Base(dir)
	panes := []pane{
		{id: "%12", cwd: "/other/api", title: "π - Fix login - api"},
		{id: "%3", cwd: dir, title: "π - " + base},
		{id: "%7", cwd: dir, title: "π - Add a CLI - " + base},
	}
	root := t.TempDir()
	older, newer := filepath.Join(root, "older.jsonl"), filepath.Join(root, "newer.jsonl")
	writeSession(t, older, "/other/api", "a", `{"type":"session_info","name":"Fix login"}`)
	writeSession(t, newer, "/other/api", "b", `{"type":"session_info","name":"Something else"}`)
	os.Chtimes(older, time.Now().Add(-2*time.Hour), time.Now().Add(-2*time.Hour))
	ages := written(panes, discover(root))
	if ages["%12"] != "2h" || ages["%3"] != "-" || ages["%7"] != "-" {
		t.Errorf("written = %v", ages)
	}

	if got := strings.Join(listing(panes[:2], ages, false), "|"); got != "3\t-\t(unnamed)|12\t2h\tFix login" {
		t.Errorf("ls = %q", got)
	}
	if got := strings.Join(listing(panes, ages, true), "|"); got != "3\t-\t"+base+"\t(unnamed)|7\t-\t"+base+"\tAdd a CLI|12\t2h\tapi\tFix login" {
		t.Errorf("ls -a = %q", got)
	}

	theme, _ := loadTheme("")
	lines := table([]string{"2\t3m\tlzp\tA long title here", "16\tnow\t.config\tShort"}, 25, theme)
	plain := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(strings.Join(lines, "|"), "")
	if plain != "2   3m   lzp      A long…|16  now  .config  Short" || !strings.Contains(lines[0], theme["project"].sgr) {
		t.Errorf("table = %q", plain)
	}
}

func TestRunning(t *testing.T) {
	msg := func(role, reason string) string {
		return fmt.Sprintf(`{"type":"message","message":{"role":%q,"stopReason":%q}}`, role, reason)
	}
	file := filepath.Join(t.TempDir(), "s.jsonl")
	for name, c := range map[string]struct {
		lines []string
		want  bool
	}{
		"new session":   {nil, false},
		"answered":      {[]string{msg("user", ""), msg("assistant", "stop"), `{"type":"session_info","name":"x"}`}, false},
		"aborted":       {[]string{msg("user", ""), msg("assistant", "aborted")}, false},
		"just prompted": {[]string{msg("assistant", "stop"), msg("user", "")}, true},
		"calling tools": {[]string{msg("user", ""), msg("assistant", "toolUse")}, true},
		"tools done":    {[]string{msg("assistant", "toolUse"), msg("toolResult", ""), msg("bashExecution", "")}, true},
	} {
		writeSession(t, file, "/work", "id", c.lines...)
		if got := running(file); got != c.want {
			t.Errorf("%s: running = %v, want %v", name, got, c.want)
		}
	}
}

func isolateTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	dir, err := os.MkdirTemp("/tmp", "lzp-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("TMUX", "")
	t.Cleanup(func() {

		if socket, _ := tmux("display-message", "-p", "#{socket_path}"); strings.Contains(socket, filepath.Base(dir)) {
			tmux("kill-server")
		}
		os.RemoveAll(dir)
	})
}

func TestFindsOpenSessionsByPaneTitle(t *testing.T) {
	isolateTmux(t)
	if out, err := tmux("-f", "/dev/null", "new-session", "-d", "-s", "base", "sleep", "30"); err != nil {
		t.Fatal(out)
	}
	tmux("split-window", "-t", "base", "sleep", "30")
	tmux("select-pane", "-t", "base:0.0", "-T", "π - Deploy  service - beta")
	tmux("select-pane", "-t", "base:0.1", "-T", "not a pi pane")
	panes := piPanes()
	if len(panes) != 1 || panes[0].title != "π - Deploy service - beta" || !strings.HasPrefix(panes[0].id, "%") || !strings.HasPrefix(panes[0].session, "$") {
		t.Fatalf("piPanes = %+v", panes)
	}

	old, cur, unnamed := &session{cwd: "/old/beta"}, &session{cwd: "/work/beta"}, &session{cwd: "/work/beta"}
	known := map[*session]indexed{
		old:     {"Deploy service", time.Unix(1, 0)},
		cur:     {"Deploy service", time.Unix(2, 0)},
		unnamed: {"", time.Unix(3, 0)},
	}
	open, lost := match(append(panes, pane{title: "π - beta"}, pane{title: "π - Renamed - beta"}), known)
	if len(open) != 1 || open[cur].id != panes[0].id {
		t.Errorf("the newest session with the pane's title should be the open one: %+v", open)
	}
	if strings.Join(lost, "|") != "π - beta|π - Renamed - beta" {
		t.Errorf("lost = %q", lost)
	}
}

func TestLayoutMatchesLazygit(t *testing.T) {
	root := t.TempDir()
	writeSession(t, filepath.Join(root, "a.jsonl"), "/work/alpha", "aaa")
	writeSession(t, filepath.Join(root, "b.jsonl"), "/work/beta", "bbb")
	g, err := gocui.NewGui(gocui.NewGuiOpts{OutputMode: gocui.OutputTrue, Headless: true, Width: 90, Height: 24})
	if err != nil {
		t.Fatal(err)
	}
	theme, _ := loadTheme("")
	a := newApp(g, root, theme)
	if project, _ := a.project(); a.tab != 0 || project != "" {
		t.Error("lzp should start on the Open tab of All projects")
	}
	a.all[0].name = "Deploy service"
	a.focus, a.tab = "projects", 1
	a.filter["sessions"] = "deploy"
	a.refresh()
	g.ForceLayoutAndRedraw()
	screen := g.Snapshot()
	for _, want := range []string{
		"╭─Status" + strings.Repeat("─", 21) + "╮╭───────",
		"│All projects → 1 session ",
		"╭─[1]─Projects───────────────╮│",
		"│All projects                ││",
		"Deploy service",
		"1 of 1─╯\n",
		"│╭─[2]─Open - All─",
		"││session bbb",
		"╯│Project: /work/beta",
		"││Deploy service",
		"─────────────────────1 of 3─╯╰─/deploy─",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("screen is missing %q", want)
		}
	}
	if strings.Contains(screen, "─Session─") {
		t.Error("the details panel has no title")
	}
	if !strings.HasSuffix(screen, "╯\n") {
		t.Error("with nothing to report there is no bottom line, so the panels reach the last row")
	}
	if t.Failed() {
		t.Log("\n" + screen)
	}

	if !strings.Contains(screen, "││  now beta Deploy service") {
		t.Errorf("a session that is not open has no status letter:\n%s", screen)
	}
	for letter, at := range map[string]pane{"R": {running: true}, "W": {}} {
		a.live = map[*session]pane{a.all[0]: at}
		a.refresh()
		g.ForceLayoutAndRedraw()
		if screen = g.Snapshot(); !strings.Contains(screen, "││"+letter+" ") || !strings.Contains(screen, " beta Deploy service") {
			t.Errorf("an open session should be marked %q:\n%s", letter, screen)
		}
	}

	a.err = "project directory not found: /gone"
	g.ForceLayoutAndRedraw()
	if screen = g.Snapshot(); !strings.Contains(screen, "\n"+a.err) || strings.Contains(screen, "Command log") {
		t.Errorf("errors belong on the bottom line, with no command log:\n%s", screen)
	}

	a.err, a.focus, a.prompting = "", "sessions", true
	g.ForceLayoutAndRedraw()
	search, _ := g.View("search")
	search.TextArea.TypeString("dep")
	search.RenderTextArea()
	a.filter["sessions"] = "dep"
	g.ForceLayoutAndRedraw()
	if screen = g.Snapshot(); !strings.Contains(screen, "╯╰─/dep ─") || !strings.HasSuffix(screen, "1 of 1─╯\n") {
		t.Errorf("the filter being typed belongs on the Sessions panel's border:\n%s", screen)
	}

	a.prompting, a.filter["sessions"], a.tab = false, "", 0
	a.live = map[*session]pane{a.all[0]: {}, a.all[1]: {running: true}}
	a.refresh()
	g.ForceLayoutAndRedraw()
	screen = g.Snapshot()
	if r, w := strings.Index(screen, "││R now alpha aaa"), strings.Index(screen, "││W now beta Deploy service"); r < 0 || w < r {
		t.Errorf("the Open tab should list the running session, then the waiting one:\n%s", screen)
	}
	a.live = nil
	a.refresh()
	g.ForceLayoutAndRedraw()
	if screen = g.Snapshot(); !strings.HasSuffix(screen, "0 of 0─╯\n") {
		t.Errorf("with nothing open the Open tab is empty:\n%s", screen)
	}
}
