package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jesseduffield/gocui"
	"golang.org/x/term"
)

type session struct {
	file, cwd, id string
	mod           time.Time
	name, prompt  string
}

func (s *session) label() string { return cmp.Or(s.name, s.prompt, s.id) }

type entry struct {
	Type, ID, Cwd, Name string
	Message             struct {
		Role, StopReason string
		Content          json.RawMessage
	}
}

func (e *entry) text() string {
	var text string
	if json.Unmarshal(e.Message.Content, &text) == nil {
		return text
	}
	var blocks []struct{ Type, Text string }
	json.Unmarshal(e.Message.Content, &blocks)
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func expand(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, rest)
	}
	return path
}

func shorten(path string) string {
	home, _ := os.UserHomeDir()
	if rest, ok := strings.CutPrefix(path+"/", home+"/"); ok && home != "" {
		return strings.TrimSuffix("~/"+rest, "/")
	}
	return path
}

func sessionsDir() string {
	agent := expand(cmp.Or(os.Getenv("PI_CODING_AGENT_DIR"), "~/.pi/agent"))
	if dir := os.Getenv("PI_CODING_AGENT_SESSION_DIR"); dir != "" {
		return expand(dir)
	}
	var settings struct{ SessionDir string }
	if data, err := os.ReadFile(filepath.Join(agent, "settings.json")); err == nil &&
		json.Unmarshal(data, &settings) == nil && settings.SessionDir != "" {
		return expand(settings.SessionDir)
	}
	return filepath.Join(agent, "sessions")
}

func discover(root string) []*session {
	var found []*session
	filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		line, _ := bufio.NewReaderSize(f, 1<<16).ReadSlice('\n')
		info, err := f.Stat()
		var h entry
		if err == nil && json.Unmarshal(line, &h) == nil && h.Type == "session" && h.ID != "" && filepath.IsAbs(h.Cwd) {
			found = append(found, &session{file: path, cwd: filepath.Clean(h.Cwd), id: h.ID, mod: info.ModTime()})
		}
		return nil
	})
	slices.SortStableFunc(found, func(a, b *session) int { return b.mod.Compare(a.mod) })
	return found
}

func scan(path string, msg func(role, text string) bool) (name string) {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	has := func(line []byte, s string) bool { return bytes.Contains(line, []byte(s)) }
	for r := bufio.NewReaderSize(f, 1<<16); ; {
		line, err := r.ReadBytes('\n')

		wanted := has(line, `"type":"session_info"`) || msg != nil && has(line, `"type":"message"`) &&
			(has(line, `"role":"user"`) || has(line, `"role":"assistant"`))
		var e entry
		if wanted && json.Unmarshal(line, &e) == nil {
			role := e.Message.Role
			if e.Type == "session_info" {
				name = clean(e.Name)
			} else if e.Type == "message" && msg != nil && (role == "user" || role == "assistant") {
				if text := strings.TrimSpace(e.text()); text != "" && !msg(role, text) {
					msg = nil
				}
			}
		}
		if err != nil {
			return name
		}
	}
}

func clean(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, text)
}

func tidy(text string) string { return strings.Join(strings.Fields(clean(text)), " ") }

func clip(text string, n int) string {
	if len(text) <= n {
		return text
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + "…"
}

func matches(query, text string) bool {
	text = strings.ToLower(text)
	for _, word := range strings.Fields(strings.ToLower(query)) {
		if !strings.Contains(text, word) {
			return false
		}
	}
	return true
}

func age(t time.Time) string {
	d := max(time.Since(t), 0)
	day := 24 * time.Hour
	for _, u := range []struct {
		size time.Duration
		unit string
	}{{365 * day, "y"}, {30 * day, "M"}, {7 * day, "w"}, {day, "d"}, {time.Hour, "h"}, {time.Minute, "m"}} {
		if d >= u.size {
			return fmt.Sprintf("%d%s", d/u.size, u.unit)
		}
	}
	return "now"
}

func running(file string) bool {
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false
	}

	start := max(0, info.Size()-1<<20)
	tail := make([]byte, info.Size()-start)
	f.ReadAt(tail, start)
	lines := bytes.Split(tail, []byte("\n"))
	if start > 0 {
		lines = lines[1:]
	}
	for i := len(lines) - 1; i >= 0; i-- {
		var e entry
		if !bytes.Contains(lines[i], []byte(`"type":"message"`)) || json.Unmarshal(lines[i], &e) != nil || e.Type != "message" {
			continue
		}
		switch reason := e.Message.StopReason; e.Message.Role {
		case "user", "toolResult":
			return true
		case "assistant":
			return reason == "toolUse" || reason == "deferred"
		}
	}
	return false
}

func tmux(args ...string) (string, error) {
	out, err := exec.Command("tmux", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

type pane struct {
	id, session, cwd, title string
	running                 bool
}

func (p pane) number() string { return strings.TrimPrefix(p.id, "%") }

func (p pane) name() string {
	rest, dir := strings.TrimPrefix(p.title, "π - "), filepath.Base(p.cwd)
	if rest == dir {
		return ""
	}
	return strings.TrimSuffix(rest, " - "+dir)
}

func paneTitle(name, cwd string) string { return "π - " + name + " - " + filepath.Base(cwd) }

func piPanes() []pane {
	out, _ := tmux("list-panes", "-a", "-F", "#{pane_id}\t#{session_id}\t#{pane_current_command}\t#{pane_current_path}\t#{pane_title}")
	var panes []pane
	for _, line := range strings.Split(out, "\n") {
		f := strings.SplitN(line, "\t", 5)
		if len(f) == 5 && strings.HasPrefix(f[4], "π - ") && !slices.Contains([]string{"fish", "zsh", "bash", "sh"}, strings.TrimPrefix(f[2], "-")) {
			panes = append(panes, pane{id: f[0], session: f[1], cwd: f[3], title: tidy(f[4])})
		}
	}
	return panes
}

func goTo(p pane) error {
	if os.Getenv("TMUX") != "" {
		if out, err := tmux("switch-client", "-t", p.id); err != nil {
			return errors.New(cmp.Or(out, err.Error()))
		}
		return nil
	}
	tmux("select-window", "-t", p.id)
	tmux("select-pane", "-t", p.id)
	cmd := exec.Command("tmux", "attach-session", "-t", p.session)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func resolve(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return path
}

func written(panes []pane, sessions []*session) map[string]string {
	names, ages := map[*session]string{}, map[string]string{}
	for _, p := range panes {
		ages[p.id] = "-"
		for _, s := range sessions {
			if p.name() == "" || s.cwd != p.cwd {
				continue
			}
			if _, seen := names[s]; !seen {
				names[s] = tidy(scan(s.file, nil))
			}
			if names[s] == p.name() {
				ages[p.id] = age(s.mod)
				break
			}
		}
	}
	return ages
}

func listing(panes []pane, ages map[string]string, all bool) []string {
	slices.SortFunc(panes, func(a, b pane) int {
		na, _ := strconv.Atoi(a.number())
		nb, _ := strconv.Atoi(b.number())
		return cmp.Compare(na, nb)
	})
	var rows []string
	for _, p := range panes {
		row := []string{p.number(), ages[p.id]}
		if all {
			row = append(row, filepath.Base(p.cwd))
		}
		rows = append(rows, strings.Join(append(row, cmp.Or(p.name(), "(unnamed)")), "\t"))
	}
	return rows
}

func table(rows []string, width int, theme map[string]colour) []string {
	var widths []int
	cells := make([][]string, len(rows))
	for i, row := range rows {
		cells[i] = strings.Split(row, "\t")
		for j, cell := range cells[i][:len(cells[i])-1] {
			if j == len(widths) {
				widths = append(widths, 0)
			}
			widths[j] = max(widths[j], utf8.RuneCountInString(cell))
		}
	}
	var lines []string
	for _, f := range cells {
		line, room := "", width
		for j, cell := range f[:len(f)-1] {
			line += theme[[]string{"accent", "age", "project"}[j]].paint(fmt.Sprintf("%-*s", widths[j], cell)) + "  "
			room -= widths[j] + 2
		}
		title := []rune(f[len(f)-1])
		if len(title) > room && room > 0 {
			title = append(title[:room-1], '…')
		}
		lines = append(lines, line+string(title))
	}
	return lines
}

func cli(args []string, root string) error {
	panes := piPanes()
	if args[0] == "ls" {
		all := slices.Contains(args[1:], "-a")
		if wd, _ := os.Getwd(); !all {
			panes = slices.DeleteFunc(panes, func(p pane) bool { return resolve(p.cwd) != resolve(wd) })
		}
		rows := listing(panes, written(panes, discover(root)), all)
		if width, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil {
			theme, err := loadTheme(themePath())
			if err != nil {
				return err
			}
			rows = table(rows, width, theme)
		}
		for _, row := range rows {
			fmt.Println(row)
		}
		return nil
	}
	if _, err := strconv.Atoi(args[0]); err != nil || len(args) > 1 {
		return errors.New("usage: lzp [ls [-a] | <number>]")
	}
	i := slices.IndexFunc(panes, func(p pane) bool { return p.number() == args[0] })
	if i < 0 {
		return fmt.Errorf("no open Pi session numbered %s; see lzp ls -a", args[0])
	}
	return goTo(panes[i])
}

type indexed struct {
	name string
	mod  time.Time
}

func match(panes []pane, known map[*session]indexed) (open map[*session]pane, lost []string) {
	byTitle := map[string]*session{}
	for s, k := range known {
		title := paneTitle(k.name, s.cwd)
		if cur := byTitle[title]; k.name != "" && (cur == nil || k.mod.After(known[cur].mod)) {
			byTitle[title] = s
		}
	}
	open = map[*session]pane{}
	for _, p := range panes {
		if s := byTitle[p.title]; s != nil {
			open[s] = p
		} else {
			lost = append(lost, p.title)
		}
	}
	return open, lost
}

type colour struct {
	attr gocui.Attribute
	sgr  string
}

func (c colour) paint(text string) string { return c.sgr + text + "\x1b[0m" }

var themeDefaults = map[string]string{
	"activeBorder":       "green bold",
	"inactiveBorder":     "default",
	"filterBorder":       "cyan bold",
	"selectedBg":         "blue",
	"inactiveSelectedBg": "bold",
	"accent":             "yellow",
	"running":            "green",
	"waiting":            "red",
	"project":            "cyan",
	"age":                "default",
}

var ansi = []string{"black", "red", "green", "yellow", "blue", "magenta", "cyan", "white", "brightblack",
	"brightred", "brightgreen", "brightyellow", "brightblue", "brightmagenta", "brightcyan", "brightwhite"}

func parseColour(spec string) (colour, error) {
	c, codes := colour{attr: gocui.ColorDefault}, []string{"0"}
	for _, word := range strings.Fields(spec) {
		i := slices.Index(ansi, word)
		rgb, err := strconv.ParseUint(strings.TrimPrefix(word, "#"), 16, 24)
		switch r, g, b := int32(rgb>>16), int32(rgb>>8&0xff), int32(rgb&0xff); {
		case word == "default":
		case word == "bold":
			c.attr, codes = c.attr|gocui.AttrBold, append(codes, "1")
		case i >= 8:
			c.attr, codes = c.attr|(gocui.ColorBlack+gocui.Attribute(i)), append(codes, strconv.Itoa(82+i))
		case i >= 0:
			c.attr, codes = c.attr|(gocui.ColorBlack+gocui.Attribute(i)), append(codes, strconv.Itoa(30+i))
		case err == nil && len(word) == 7 && word[0] == '#':
			c.attr, codes = c.attr|gocui.NewRGBColor(r, g, b), append(codes, fmt.Sprintf("38;2;%d;%d;%d", r, g, b))
		default:
			return c, fmt.Errorf("unknown colour %q", word)
		}
	}
	c.sgr = "\x1b[" + strings.Join(codes, ";") + "m"
	return c, nil
}

func themePath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(cmp.Or(os.Getenv("XDG_CONFIG_HOME"), filepath.Join(home, ".config")), "lzp", "theme.json")
}

func loadTheme(path string) (map[string]colour, error) {
	specs := maps.Clone(themeDefaults)
	if data, err := os.ReadFile(path); err == nil {
		var file map[string]string
		if err := json.Unmarshal(data, &file); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		for key, spec := range file {
			if _, known := specs[key]; !known {
				return nil, fmt.Errorf("%s: unknown entry %q", path, key)
			}
			specs[key] = spec
		}
	}
	theme := map[string]colour{}
	for key, spec := range specs {
		c, err := parseColour(spec)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", path, key, err)
		}
		theme[key] = c
	}
	return theme, nil
}

type app struct {
	g         *gocui.Gui
	theme     map[string]colour
	all       []*session
	projects  []string
	live      map[*session]pane
	filter    map[string]string
	focus     string
	tab       int
	prompting bool
	popup     bool
	done      bool
	launch    func() error
	err       string
	indexed   int

	shownProjects []string
	shownSessions []*session
	pIdx, sIdx    int
}

func newApp(g *gocui.Gui, root string, theme map[string]colour) *app {
	a := &app{g: g, theme: theme, all: discover(root), projects: []string{""},
		filter: map[string]string{}, focus: "sessions"}
	for _, s := range a.all {
		if !slices.Contains(a.projects, s.cwd) {
			a.projects = append(a.projects, s.cwd)
		}
	}

	a.shownProjects = a.projects

	g.Highlight, g.ShowListFooter = true, true
	g.SetManagerFunc(a.layout)
	a.layout(g)
	search, _ := g.View("search")
	search.Editor = gocui.EditorFunc(func(v *gocui.View, key gocui.Key, ch rune, mod gocui.Modifier) bool {
		handled := gocui.SimpleEditor(v, key, ch, mod)
		a.filter[a.focus] = v.TextArea.GetContent()
		a.refresh()
		return handled
	})
	a.refresh()
	a.keys()
	return a
}

func (a *app) project() (string, bool) {
	if a.pIdx < len(a.shownProjects) {
		return a.shownProjects[a.pIdx], true
	}
	return "", false
}

func (a *app) session() *session {
	if a.sIdx < len(a.shownSessions) {
		return a.shownSessions[a.sIdx]
	}
	return nil
}

func (a *app) list(view string, lines []string, idx int) {
	v, _ := a.g.View(view)

	v.SetContent(cmp.Or(strings.Join(lines, "\n"), " "))
	v.Footer = fmt.Sprintf("%d of %d", min(idx+1, len(lines)), len(lines))
}

func (a *app) refresh() {
	oldProject, _ := a.project()
	oldSession := a.session()

	var lines []string
	a.shownProjects = nil
	for _, p := range a.projects {
		label := cmp.Or(shorten(p), "All projects")
		if matches(a.filter["projects"], label) {
			a.shownProjects, lines = append(a.shownProjects, p), append(lines, label)
		}
	}
	a.pIdx = max(0, slices.Index(a.shownProjects, oldProject))
	a.list("projects", lines, a.pIdx)

	project, ok := a.project()
	rows := a.all
	if a.tab == 0 {
		rows = nil
		for _, busy := range []bool{true, false} {
			for _, s := range a.all {
				if at, open := a.live[s]; open && at.running == busy {
					rows = append(rows, s)
				}
			}
		}
	}
	a.shownSessions, lines = nil, nil
	for _, s := range rows {
		if !ok || project != "" && s.cwd != project {
			continue
		}
		label, searched := s.label(), s.name+" "+s.prompt+" "+s.id
		status := "  " + a.theme["age"].paint(fmt.Sprintf("%-3s", age(s.mod)))
		if project == "" {
			label, searched = a.theme["project"].paint(filepath.Base(s.cwd))+" "+label, searched+" "+s.cwd
		}
		if at, open := a.live[s]; open {
			letter, state := "W", "waiting"
			if at.running {
				letter, state = "R", "running"
			}
			status, searched = a.theme[state].paint(fmt.Sprintf("%s %-3s", letter, age(s.mod))), searched+" "+state
		}
		if matches(a.filter["sessions"], searched) {
			a.shownSessions = append(a.shownSessions, s)
			lines = append(lines, status+" "+label)
		}
	}
	a.sIdx = max(0, slices.Index(a.shownSessions, oldSession))
	a.list("sessions", lines, a.sIdx)

	status, _ := a.g.View("status")
	name := "All projects"
	if !ok {
		name = "No project"
	} else if project != "" {
		name = filepath.Base(project)
	}
	count := fmt.Sprintf("%d sessions", len(a.shownSessions))
	if len(a.shownSessions) == 1 {
		count = "1 session"
	}
	status.SetContent(name + " → " + a.theme["accent"].paint(count))
	if a.indexed < len(a.all) {
		fmt.Fprint(status, " "+a.theme["age"].paint(fmt.Sprintf("indexing %d/%d", a.indexed, len(a.all))))
	}

	details := ""
	if s := a.session(); s != nil {
		details = fmt.Sprintf("%s\nProject: %s\nDate:    %s\n\n%s", a.theme["accent"].paint("session "+s.id),
			shorten(s.cwd), s.mod.Format("Mon Jan 2 15:04:05 2006"), s.label())
	}
	v, _ := a.g.View("main")
	v.SetContent(details)
}

func (a *app) watch() {
	known := map[*session]indexed{}
	index := func(s *session) {
		var mod time.Time
		if info, err := os.Stat(s.file); err == nil {
			mod = info.ModTime()
		}
		var prompt string
		name := tidy(scan(s.file, func(role, text string) bool {
			if role == "user" {
				prompt = clip(tidy(text), 300)
			}
			return prompt == ""
		}))
		known[s] = indexed{name, mod}
		a.g.UpdateAsync(func(*gocui.Gui) error {
			s.name, s.prompt = name, prompt
			if a.indexed++; a.indexed%64 == 0 || a.indexed >= len(a.all) {
				a.refresh()
			}
			return nil
		})
	}

	tried := map[string]bool{}
	turns := map[*session]time.Time{}
	state := map[*session]bool{}

	poll := func(settled bool) {
		panes := piPanes()
		open, lost := match(panes, known)

		if lost = slices.DeleteFunc(lost, func(title string) bool { return tried[title] }); settled && len(lost) > 0 {
			for _, s := range a.all {
				suffix := " - " + filepath.Base(s.cwd)
				if !slices.ContainsFunc(lost, func(title string) bool { return strings.HasSuffix(title, suffix) }) {
					continue
				}
				if info, err := os.Stat(s.file); err == nil && info.ModTime().After(known[s].mod) {
					index(s)
				}
			}
			if open, lost = match(panes, known); len(lost) > 0 {
				for _, title := range lost {
					tried[title] = true
				}
			}
		}
		for s, p := range open {
			if info, err := os.Stat(s.file); err == nil && !info.ModTime().Equal(turns[s]) {
				turns[s], state[s] = info.ModTime(), running(s.file)
			}
			p.running = state[s]
			open[s] = p
		}

		mods := maps.Clone(turns)
		a.g.Update(func(*gocui.Gui) error {
			if !maps.Equal(a.live, open) {
				for s := range open {
					if mod, ok := mods[s]; ok {
						s.mod = mod
					}
				}
				a.live = open
				a.refresh()
			}
			return nil
		})
	}

	for i, s := range a.all {
		if index(s); i%256 == 255 {
			poll(false)
		}
	}
	for tick := time.Tick(2 * time.Second); ; <-tick {
		poll(true)
	}
}

func (a *app) resume(s *session) error {
	if info, err := os.Stat(s.cwd); err != nil || !info.IsDir() {
		return fmt.Errorf("project directory not found: %s", s.cwd)
	}
	pi, err := exec.LookPath("pi")
	if err != nil {
		return errors.New("pi is not on PATH")
	}
	pi, _ = filepath.Abs(pi)
	if !a.popup {
		a.done, a.launch = true, func() error {
			if err := os.Chdir(s.cwd); err != nil {
				return err
			}
			return syscall.Exec(pi, []string{"pi", "--session", s.file}, os.Environ())
		}
		return nil
	}
	args := []string{"new-window"}
	for _, key := range []string{"PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR"} {
		if value := os.Getenv(key); value != "" {
			abs, _ := filepath.Abs(expand(value))
			args = append(args, "-e", key+"="+abs+"/")
		}
	}

	args = append(args, "/bin/sh", "-c", `cd "$1" && exec "$2" --session "$3"`, "lzp", s.cwd+"/", pi, s.file)
	if out, err := tmux(args...); err != nil {
		return errors.New(cmp.Or(out, err.Error()))
	}
	a.done = true
	return nil
}

func (a *app) jump() {
	s := a.session()
	if s == nil {
		return
	}
	at, open := a.live[s]
	var err error
	if !open {
		err = a.resume(s)
	} else {
		if os.Getenv("TMUX") == "" {
			a.g.Suspend()
			defer a.g.Resume()
		}
		err = goTo(at)
		a.done = a.popup && err == nil
	}
	if err != nil {
		a.err = tidy(err.Error())
	}
}

func (a *app) move(delta int) {
	if a.focus == "projects" {
		a.pIdx = max(0, min(a.pIdx+delta, len(a.shownProjects)-1))
	} else {
		a.sIdx = max(0, min(a.sIdx+delta, len(a.shownSessions)-1))
	}
	a.refresh()
}

func (a *app) keys() {
	bind := func(view string, handler func(), keys ...any) {
		for _, key := range keys {
			a.g.SetKeybinding(view, key, gocui.ModNone, func(*gocui.Gui, *gocui.View) error {
				a.err = ""
				if handler(); a.done {
					return gocui.ErrQuit
				}
				return nil
			})
		}
	}
	quit := func(*gocui.Gui, *gocui.View) error { return gocui.ErrQuit }
	a.g.SetKeybinding("", gocui.KeyCtrlC, gocui.ModNone, quit)
	for _, name := range []string{"projects", "sessions"} {
		v, _ := a.g.View(name)
		a.g.SetKeybinding(name, 'q', gocui.ModNone, quit)
		bind(name, func() { a.move(1) }, 'j', gocui.KeyArrowDown)
		bind(name, func() { a.move(-1) }, 'k', gocui.KeyArrowUp)
		bind(name, func() { a.move(v.InnerHeight()) }, '.')
		bind(name, func() { a.move(-v.InnerHeight()) }, ',')
		bind(name, func() { a.move(-len(a.all)) }, '<', gocui.KeyHome)
		bind(name, func() { a.move(len(a.all)) }, '>', gocui.KeyEnd)
		bind(name, func() { a.focus = "projects" }, '1', 'h', gocui.KeyArrowLeft)
		bind(name, func() { a.focus = "sessions" }, '2', 'l', gocui.KeyArrowRight)
		bind(name, func() { a.filter[name] = ""; a.refresh() }, gocui.KeyEsc)
		bind(name, func() {
			search, _ := a.g.View("search")
			search.ClearTextArea()
			search.TextArea.TypeString(a.filter[name])
			search.RenderTextArea()
			a.prompting = true
		}, '/')
	}
	bind("projects", func() { a.focus = "sessions" }, gocui.KeyEnter, gocui.KeySpace, gocui.KeyTab, gocui.KeyBacktab)
	bind("sessions", func() { a.focus = "projects" }, gocui.KeyTab, gocui.KeyBacktab)
	bind("sessions", a.jump, gocui.KeyEnter, gocui.KeySpace)
	bind("sessions", func() { a.tab = 1 - a.tab; a.refresh() }, '[', ']')
	bind("search", func() { a.prompting = false }, gocui.KeyEnter)
	bind("search", func() { a.prompting = false; a.filter[a.focus] = ""; a.refresh() }, gocui.KeyEsc)
}

func (a *app) layout(g *gocui.Gui) error {
	w, h := g.Size()
	framed := func(name, prefix, title string, x0, y0, x1, y1 int) *gocui.View {
		v, _ := g.SetView(name, x0, y0, x1, y1, 0)
		v.Title, v.TitlePrefix, v.FrameRunes = title, prefix, []rune{'─', '│', '╭', '╮', '╰', '╯'}
		v.Visible, v.SelBgColor, v.InactiveViewSelBgColor = true, a.theme["selectedBg"].attr, a.theme["inactiveSelectedBg"].attr
		v.FrameColor, v.TitleColor = a.theme["inactiveBorder"].attr, a.theme["inactiveBorder"].attr
		return v
	}

	bottom := h - 1
	if a.err != "" {
		bottom--
	}

	side, detailsBottom := w/3, 1+min(8, h/3)
	framed("status", "", "Status", 0, 0, side-1, 2)
	projects := framed("projects", "[1]", "Projects", 0, 3, side-1, bottom)
	framed("main", "", "", side, 0, w-1, detailsBottom).Wrap = true
	sessions := framed("sessions", "[2]", "", side, detailsBottom+1, w-1, bottom)
	sessions.Tabs, sessions.TabIndex, sessions.SelFgColor = []string{"Open", "All"}, a.tab, a.theme["activeBorder"].attr

	line := func(name, text string, x, y int) *gocui.View {
		v, _ := g.SetView(name, x-1, y-1, x+utf8.RuneCountInString(text), y+1, 0)
		v.Frame, v.Visible = false, text != ""
		v.SetContent(text)
		return v
	}
	line("error", a.err, 0, h-1).FgColor = gocui.ColorRed

	query := a.filter[a.focus]
	for _, v := range []*gocui.View{projects, sessions} {
		x0, _, x1, y1 := v.Dimensions()
		typing := a.prompting && a.focus == v.Name()
		text := "/" + a.filter[v.Name()]
		if typing {
			text = "/"
		} else if text == "/" {
			text = ""
		}
		line(v.Name()+"-filter", text, x0+2, y1)

		if typing {
			v.FrameColor, v.TitleColor = a.theme["filterBorder"].attr, a.theme["filterBorder"].attr
		}
		if a.focus == v.Name() {
			width := max(1, min(utf8.RuneCountInString(query)+1, x1-x0-14))
			search, _ := g.SetView("search", x0+2, y1-1, x0+3+width, y1+1, 0)
			search.Frame, search.Editable, search.Visible = false, true, typing
		}
	}

	current := a.focus
	if a.prompting {
		current = "search"
	}
	g.SetCurrentView(current)
	g.Cursor = a.prompting
	g.SelFrameColor = a.theme["activeBorder"].attr
	if query != "" {
		g.SelFrameColor = a.theme["filterBorder"].attr
	}
	g.SelFgColor = g.SelFrameColor

	for v, idx := range map[*gocui.View]int{projects: a.pIdx, sessions: a.sIdx} {
		v.Highlight, v.HighlightInactive = true, v.Name() != current

		height := v.InnerHeight()
		margin := min(2, (height-1)/2)
		origin := max(min(v.OriginY(), idx-margin), idx-height+1+margin)
		origin = max(0, min(origin, v.LinesHeight()-height))
		v.SetOrigin(0, origin)
		v.SetCursor(0, idx-origin)
	}

	limit := framed("limit", "", "", 0, 0, w-1, h-1)
	limit.SetContent("Not enough space to render panels")
	tooSmall := w < 40 || h < 16
	for _, v := range g.Views() {
		v.Visible = v.Visible && tooSmall == (v == limit)
	}
	return nil
}

func main() {
	dir := flag.String("sessions-dir", "", "override Pi's session storage directory")
	popup := flag.Bool("popup", false, "running in a tmux popup: exit once a session is chosen, and resume closed ones in a new window")
	flag.Parse()
	fail := func(err error) {
		fmt.Fprintln(os.Stderr, "lzp:", err)
		os.Exit(1)
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		fail(errors.New("tmux must be on PATH"))
	}
	root, _ := filepath.Abs(cmp.Or(*dir, sessionsDir()))
	if flag.NArg() > 0 {
		if err := cli(flag.Args(), root); err != nil {
			fail(err)
		}
		return
	}
	theme, err := loadTheme(themePath())
	if err != nil {
		fail(err)
	}

	g, err := gocui.NewGui(gocui.NewGuiOpts{OutputMode: gocui.OutputTrue})
	if err != nil {
		fail(err)
	}
	a := newApp(g, root, theme)
	a.popup = *popup
	go a.watch()
	err = g.MainLoop()
	g.Close()
	if err != nil && !errors.Is(err, gocui.ErrQuit) {
		fail(err)
	}
	if a.launch != nil {
		fail(a.launch())
	}
}
