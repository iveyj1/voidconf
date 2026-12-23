// Package tui is the interactive front end: browse topics, queue changes,
// review the resulting diff and actions, then apply them in one step.
package tui

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"voidconf/internal/core"
)

type mode int

const (
	browse mode = iota
	editText
	pickEnum
	search
	review
	password
	applying
	applied
	confirmQuit
	askReboot
	help
)

type (
	editorDone  struct{ err error }
	sudoChecked struct{ ok bool }
	svcTick     struct{}
	// applyEvent is one line of output from the apply script, or its end.
	applyEvent struct {
		line string
		done bool
		code int
		err  error
	}
)

type model struct {
	app     *core.App
	ti      int   // selected topic
	si      []int // selected setting, per topic
	inList  bool  // focus is on the settings list
	pending map[string]core.Edit
	mode    mode

	input    textinput.Model
	inputErr string

	opts   []string // enum picker: all options
	filter string   // picker and search
	pi     int

	plan   *core.Plan
	scroll int

	// one apply run
	argv     []string
	cleanup  func()
	events   chan applyEvent
	log      []string
	sawStep  bool // the script itself started, so sudo let us in
	viaSudo  bool
	pw       textinput.Model
	pwErr    string
	spin     spinner.Model
	exitCode int
	exitErr  error

	status    string
	statusBad bool
	w, h      int
}

// Options selects the look. Empty fields mean the defaults.
type Options struct {
	Theme string // see ThemeNames
	Icons string // nerd | unicode | ascii
}

// Run starts the interactive editor.
func Run(app *core.App, opt Options) error {
	if err := setLook(opt); err != nil {
		return err
	}
	_, err := tea.NewProgram(newModel(app), tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	return err
}

func newModel(app *core.App) model {
	in := textinput.New()
	in.Prompt = ""
	in.TextStyle = ui.text
	in.Cursor.Style = ui.accent
	pw := textinput.New()
	pw.Prompt = ""
	pw.EchoMode = textinput.EchoPassword
	pw.EchoCharacter = []rune(ui.g.Dot)[0]
	pw.TextStyle = ui.text
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot), spinner.WithStyle(ui.accent))
	if ui.g.Dot == "*" { // ascii set
		sp.Spinner = spinner.Line
	}
	return model{app: app, si: make([]int, len(app.Reg.Topics)), pending: map[string]core.Edit{},
		input: in, pw: pw, spin: sp}
}

func svcTicker() tea.Cmd {
	return tea.Tick(3*time.Second, func(time.Time) tea.Msg { return svcTick{} })
}

func (m model) Init() tea.Cmd { return svcTicker() }

// ---- helpers ----

func (m *model) topic() *core.Topic { return m.app.Reg.Topics[m.ti] }

// current is the setting the detail pane describes.
func (m *model) current() *core.State {
	if m.mode == search {
		if res := m.results(); m.pi < len(res) {
			return m.app.States[res[m.pi].ID]
		}
		return nil
	}
	t := m.topic()
	if len(t.Settings) == 0 {
		return nil
	}
	return m.app.States[t.Settings[m.si[m.ti]].ID]
}

func (m *model) say(format string, a ...any) {
	m.status, m.statusBad = fmt.Sprintf(format, a...), false
}
func (m *model) warn(format string, a ...any) {
	m.status, m.statusBad = fmt.Sprintf(format, a...), true
}

// shownValue is the value a row should display, counting a queued edit.
func (m *model) shownValue(st *core.State) (val, origin string, queued bool) {
	if e, ok := m.pending[st.S.ID]; ok {
		if e.Unset {
			return st.S.Default, "default", true
		}
		return e.Value, "set", true
	}
	val, origin = st.Value()
	return val, origin, false
}

func (m *model) queue(st *core.State, value string) {
	if err := st.S.Check(value); err != nil {
		m.warn("%s: %v", st.S.Label, err)
		return
	}
	if cur, origin := st.Value(); origin == "set" && cur == value {
		delete(m.pending, st.S.ID)
	} else {
		m.pending[st.S.ID] = core.Edit{ID: st.S.ID, Value: value}
	}
	m.say("")
}

func (m *model) edits() []core.Edit {
	var out []core.Edit
	for _, s := range m.app.Reg.All() { // registry order keeps plans stable
		if e, ok := m.pending[s.ID]; ok {
			out = append(out, e)
		}
	}
	return out
}

// filtered is the enum picker's option list narrowed by the filter.
func (m *model) filtered() []string {
	if m.filter == "" {
		return m.opts
	}
	var out []string
	f := strings.ToLower(m.filter)
	for _, o := range m.opts {
		if strings.Contains(strings.ToLower(o), f) {
			out = append(out, o)
		}
	}
	return out
}

// results is every setting matching all words of the search filter, those
// matching in the label first.
func (m *model) results() []*core.Setting {
	words := strings.Fields(strings.ToLower(m.filter))
	has := func(hay string) bool {
		hay = strings.ToLower(hay)
		for _, w := range words {
			if !strings.Contains(hay, w) {
				return false
			}
		}
		return true
	}
	var byLabel, other []*core.Setting
	for _, s := range m.app.Reg.All() {
		switch {
		case has(s.Topic + " " + s.Label):
			byLabel = append(byLabel, s)
		case has(s.Topic + " " + s.Label + " " + s.ID + " " + s.Key + " " + s.Help):
			other = append(other, s)
		}
	}
	return append(byLabel, other...)
}

// jumpTo selects a setting in the normal view.
func (m *model) jumpTo(s *core.Setting) {
	for ti, t := range m.app.Reg.Topics {
		for si, x := range t.Settings {
			if x == s {
				m.ti, m.si[ti], m.inList = ti, si, true
			}
		}
	}
	m.mode = browse
}

func (m *model) startEdit() {
	st := m.current()
	if st == nil {
		return
	}
	if !st.Editable() {
		m.warn("%s can't be changed safely here. Press e to edit the file.", st.S.Label)
		return
	}
	val, _, _ := m.shownValue(st)
	switch st.S.Type {
	case "bool":
		next := st.S.Values[0]
		if val == next {
			next = st.S.Values[1]
		}
		m.queue(st, next)
	case "enum":
		m.opts, m.filter, m.pi = st.S.OptionList(), "", 0
		for i, o := range m.opts {
			if o == val {
				m.pi = i
			}
		}
		m.mode = pickEnum
	default:
		m.input.SetValue(val)
		m.input.CursorEnd()
		m.input.Focus()
		m.inputErr = ""
		m.mode = editText
	}
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	if err != nil {
		return -1
	}
	return 0
}

// ---- applying ----

// launch runs the staged script, feeding its output back line by line.
func (m *model) launch(prefix []string, stdin string) tea.Cmd {
	argv := append(append([]string{}, prefix...), m.argv...)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = strings.NewReader(stdin)
	ch := make(chan applyEvent, 64)
	m.events, m.log, m.sawStep, m.mode = ch, nil, false, applying
	r, w, err := os.Pipe()
	if err == nil {
		cmd.Stdout, cmd.Stderr = w, w
		err = cmd.Start()
		w.Close()
	}
	if err != nil {
		ch <- applyEvent{done: true, code: -1, err: err}
		return waitEvent(ch)
	}
	go func() {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			ch <- applyEvent{line: sc.Text()}
		}
		r.Close()
		err := cmd.Wait()
		ch <- applyEvent{done: true, code: exitCode(err), err: err}
	}()
	return tea.Batch(waitEvent(ch), m.spin.Tick)
}

func waitEvent(ch chan applyEvent) tea.Cmd { return func() tea.Msg { return <-ch } }

func (m *model) askPassword() tea.Cmd {
	m.pw.SetValue("")
	m.mode = password
	return m.pw.Focus()
}

// finishApply leaves the progress screen and reports the outcome.
func (m *model) finishApply() {
	m.mode = browse
	switch m.exitCode {
	case 0, 2:
		m.pending = map[string]core.Edit{}
		if m.exitCode == 2 {
			m.warn("Saved, but an activation step failed.")
		} else {
			m.say("Applied.")
		}
		switch {
		case m.plan.NeedsReboot() && m.app.Sandbox:
			m.say("Applied. On the real system this would need a reboot.")
		case m.plan.NeedsReboot():
			m.mode = askReboot
		case m.plan.NeedsRelogin():
			m.say("Applied. Log out and back in for it to take effect.")
		}
	case 1:
		m.warn("Not applied; nothing was changed.")
	default:
		m.warn("Could not run the apply step: %v", m.exitErr)
	}
}

// ---- update ----

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		return m, nil

	case svcTick:
		if m.mode == browse || m.mode == search {
			core.RefreshServices(m.app.States)
		}
		return m, svcTicker()

	case spinner.TickMsg:
		if m.mode != applying {
			return m, nil
		}
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd

	case editorDone:
		m.app.Reload()
		if msg.err != nil {
			m.warn("Editor: %v", msg.err)
		} else {
			m.say("Reloaded after editing. Changes made in the editor are not activated automatically.")
		}
		return m, nil

	case sudoChecked:
		if msg.ok {
			return m, m.launch([]string{"sudo", "-n", "--"}, "")
		}
		m.pwErr = ""
		return m, m.askPassword()

	case applyEvent:
		if !msg.done {
			m.log = append(m.log, msg.line)
			m.sawStep = m.sawStep || strings.HasPrefix(msg.line, "==> ")
			return m, waitEvent(m.events)
		}
		if m.viaSudo && !m.sawStep && msg.code != 0 {
			// sudo turned us away before the script ran: ask (again).
			if m.pwErr = ""; m.pw.Value() != "" {
				m.pwErr = "That password was not accepted."
			}
			return m, m.askPassword()
		}
		m.pw.SetValue("")
		m.cleanup()
		m.app.Reload()
		m.exitCode, m.exitErr, m.mode = msg.code, msg.err, applied
		return m, nil

	case tea.MouseMsg:
		return m.updateMouse(msg)

	case tea.KeyMsg:
		switch m.mode {
		case editText:
			return m.updateText(msg)
		case pickEnum, search:
			return m.updateFilter(msg)
		case review:
			return m.updateReview(msg)
		case password:
			return m.updatePassword(msg)
		case applying:
			return m, nil // let it finish
		case applied:
			m.finishApply()
			return m, nil
		case help:
			m.mode = browse
			return m, nil
		case confirmQuit:
			if k := msg.String(); k == "y" || k == "Y" {
				return m, tea.Quit
			}
			m.mode = browse
			return m, nil
		case askReboot:
			m.mode = browse
			if k := msg.String(); k == "y" || k == "Y" {
				args := []string{"shutdown", "-r", "now"}
				if os.Geteuid() != 0 {
					args = append([]string{"sudo"}, args...)
				}
				return m, tea.ExecProcess(exec.Command(args[0], args[1:]...), func(error) tea.Msg { return nil })
			}
			m.say("Applied. Reboot when convenient for it to take effect.")
			return m, nil
		}
		return m.updateBrowse(msg)
	}
	return m, nil
}

func (m *model) move(d int) {
	if m.inList {
		if n := len(m.topic().Settings); n > 0 {
			m.si[m.ti] = min(max(m.si[m.ti]+d, 0), n-1)
		}
	} else {
		m.ti = min(max(m.ti+d, 0), len(m.app.Reg.Topics)-1)
	}
}

func (m model) updateBrowse(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	st := m.current()
	m.status = ""
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "q":
		if len(m.pending) > 0 {
			m.mode = confirmQuit
			return m, nil
		}
		return m, tea.Quit
	case "?":
		m.mode = help
	case "/":
		m.filter, m.pi, m.mode = "", 0, search
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "pgup":
		m.move(-10)
	case "pgdown":
		m.move(10)
	case "home", "g":
		m.move(-1 << 20)
	case "end", "G":
		m.move(1 << 20)
	case "left", "h":
		m.inList = false
	case "right", "l", "tab":
		m.inList = !m.inList || msg.String() != "tab"
	case "enter", " ":
		if !m.inList {
			m.inList = true
		} else {
			m.startEdit()
		}
	case "d":
		if st == nil || !m.inList {
			break
		}
		switch {
		case !st.Editable():
			m.warn("%s can't be changed safely here. Press e to edit the file.", st.S.Label)
		case st.S.Backend == "file" || st.S.Backend == "symlink" || st.S.Backend == "service":
			m.warn("%s has no default to return to.", st.S.Label)
		case !st.R.Set:
			delete(m.pending, st.S.ID)
			m.say("%s is already at its default.", st.S.Label)
		default:
			m.pending[st.S.ID] = core.Edit{ID: st.S.ID, Unset: true}
			m.say("")
		}
	case "u":
		if st != nil {
			delete(m.pending, st.S.ID)
			m.say("")
		}
	case "r":
		m.app.Reload()
		m.say("Reloaded.")
	case "e":
		if st == nil || !m.inList {
			break
		}
		return m, tea.ExecProcess(m.app.EditorCmd(st), func(err error) tea.Msg { return editorDone{err} })
	case "a":
		if len(m.pending) == 0 {
			m.say("No changes to apply.")
			break
		}
		plan, err := m.app.Plan(m.edits())
		switch {
		case err != nil:
			m.warn("%v", err)
		case plan.Empty():
			m.pending = map[string]core.Edit{}
			m.say("Those values are already in place; nothing to do.")
		default:
			m.plan, m.scroll, m.mode = plan, 0, review
		}
	}
	return m, nil
}

func (m model) updateText(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "ctrl+c":
		m.mode = browse
		return m, nil
	case "enter":
		st := m.current()
		v := strings.TrimSpace(m.input.Value())
		if err := st.S.Check(v); err != nil {
			m.inputErr = err.Error()
			return m, nil
		}
		m.queue(st, v)
		m.mode = browse
		return m, nil
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.inputErr = ""
	return m, cmd
}

// choose accepts the highlighted row of the enum picker or the search.
func (m *model) choose() {
	if m.mode == search {
		if res := m.results(); m.pi < len(res) {
			m.jumpTo(res[m.pi])
		}
		return
	}
	shown := m.filtered()
	if m.pi < len(shown) {
		choice := shown[m.pi]
		m.mode = browse
		m.queue(m.current(), choice)
	}
}

func (m *model) filterLen() int {
	if m.mode == search {
		return len(m.results())
	}
	return len(m.filtered())
}

func (m model) updateFilter(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	last := max(m.filterLen()-1, 0)
	switch msg.String() {
	case "esc", "ctrl+c":
		m.mode = browse
	case "enter":
		m.choose()
	case "up", "ctrl+p":
		m.pi = max(m.pi-1, 0)
	case "down", "ctrl+n":
		m.pi = min(m.pi+1, last)
	case "pgup":
		m.pi = max(m.pi-10, 0)
	case "pgdown":
		m.pi = min(m.pi+10, last)
	case "ctrl+u":
		m.filter, m.pi = "", 0
	case "backspace":
		if r := []rune(m.filter); len(r) > 0 {
			m.filter, m.pi = string(r[:len(r)-1]), 0
		}
	default:
		if msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace {
			m.filter, m.pi = m.filter+string(msg.Runes), 0
		}
	}
	return m, nil
}

func (m model) updateReview(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "q", "n":
		m.mode = browse
	case "up", "k":
		m.scroll = max(m.scroll-1, 0)
	case "down", "j":
		m.scroll++
	case "pgup":
		m.scroll = max(m.scroll-10, 0)
	case "pgdown", " ":
		m.scroll += 10
	case "enter", "y":
		argv, cleanup, err := m.app.ApplyArgv(m.plan, false)
		if err != nil {
			m.mode = browse
			m.warn("%v", err)
			return m, nil
		}
		m.argv, m.cleanup, m.viaSudo = argv, cleanup, m.app.NeedsSudo()
		if !m.viaSudo {
			return m, m.launch(nil, "")
		}
		// Use a cached sudo session when there is one; otherwise ask here.
		return m, func() tea.Msg { return sudoChecked{exec.Command("sudo", "-n", "true").Run() == nil} }
	}
	return m, nil
}

func (m model) updatePassword(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "ctrl+c":
		m.pw.SetValue("")
		m.cleanup()
		m.mode = review
		return m, nil
	case "enter":
		if m.pw.Value() == "" {
			return m, nil
		}
		// -S reads the password from stdin; it never appears in argv.
		return m, m.launch([]string{"sudo", "-S", "-p", "", "--"}, m.pw.Value()+"\n")
	}
	var cmd tea.Cmd
	m.pw, cmd = m.pw.Update(msg)
	return m, cmd
}

func (m model) updateMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if msg.Action != tea.MouseActionPress {
		return m, nil
	}
	wheel := 0
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		wheel = -1
	case tea.MouseButtonWheelDown:
		wheel = 1
	case tea.MouseButtonLeft:
	default:
		return m, nil
	}
	lay := m.layout()
	inBody := msg.Y >= 2 && msg.Y < lay.bodyH
	switch m.mode {
	case review:
		m.scroll = max(m.scroll+3*wheel, 0)
	case pickEnum, search:
		n := m.filterLen()
		if wheel != 0 {
			m.pi = min(max(m.pi+wheel, 0), max(n-1, 0))
			break
		}
		start, _ := window(m.pi, n, lay.bodyH-4)
		if row := start + msg.Y - 4; inBody && msg.X >= lay.leftW && msg.Y >= 4 && row < n {
			m.pi = row
			m.choose()
		}
	case browse:
		left := msg.X < lay.leftW
		if wheel != 0 {
			m.inList = !left
			m.move(wheel)
			break
		}
		if !inBody {
			break
		}
		m.status = ""
		if left {
			if row := msg.Y - 2; row < len(m.app.Reg.Topics) {
				m.ti, m.inList = row, false
			}
			break
		}
		n := len(m.topic().Settings)
		start, _ := window(m.si[m.ti], n, lay.bodyH-2)
		if row := start + msg.Y - 2; row < n {
			again := m.inList && row == m.si[m.ti]
			m.si[m.ti], m.inList = row, true
			if again { // a second click on the selected row changes it
				m.startEdit()
			}
		}
	}
	return m, nil
}
