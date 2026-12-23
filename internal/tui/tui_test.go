package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"voidconf/internal/core"
)

// testModel runs the built-in registry over an almost empty root.
func testModel(t *testing.T) model {
	t.Helper()
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "etc"), 0o755)
	os.WriteFile(filepath.Join(root, "etc/hostname"), []byte("box\n"), 0o644)
	app, err := core.NewApp(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := setLook(Options{Icons: "ascii"}); err != nil {
		t.Fatal(err)
	}
	return send(newModel(app), tea.WindowSizeMsg{Width: 100, Height: 30})
}

func send(m model, msgs ...tea.Msg) model {
	for _, msg := range msgs {
		next, _ := m.Update(msg)
		m = next.(model)
	}
	return m
}

func keys(m model, s string) model {
	for _, r := range s {
		m = send(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	return m
}

func click(x, y int) tea.MouseMsg {
	return tea.MouseMsg{X: x, Y: y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft}
}

func TestMouse(t *testing.T) {
	m := testModel(t)
	right := m.layout().leftW + 5
	m = send(m, click(3, 4)) // third topic
	if m.topic().Name != "Kernel tuning" || m.inList {
		t.Fatalf("topic click: %q inList=%v", m.topic().Name, m.inList)
	}
	m = send(m, click(right, 3)) // second setting: selects only
	if m.current().S.ID != "sysctl.ip_forward" || !m.inList || len(m.pending) != 0 {
		t.Fatalf("select click: %s pending=%v", m.current().S.ID, m.pending)
	}
	m = send(m, click(right, 3)) // again: toggles
	if _, ok := m.pending["sysctl.ip_forward"]; !ok {
		t.Fatal("second click did not toggle")
	}
	m = send(m, tea.MouseMsg{X: right, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
	if m.current().S.ID != "sysctl.sysrq" {
		t.Fatalf("wheel: %s", m.current().S.ID)
	}
	m = send(m, click(right, 20)) // below the list: ignored
	if m.current().S.ID != "sysctl.sysrq" {
		t.Fatal("click outside the list moved the selection")
	}
}

func TestSearchJumps(t *testing.T) {
	m := keys(testModel(t), "/ssh pass")
	if got := m.current().S.ID; got != "ssh.password_auth" {
		t.Fatalf("label matches should rank first, got %s", got)
	}
	if !strings.Contains(m.View(), "Search all settings") {
		t.Error("search panel not drawn")
	}
	m = send(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.mode != browse || m.topic().Name != "SSH server" || m.current().S.ID != "ssh.password_auth" || !m.inList {
		t.Fatalf("jump failed: mode=%d topic=%s", m.mode, m.topic().Name)
	}
	m = keys(m, "/")
	m = send(m, click(m.layout().leftW+5, 4)) // first result row
	if m.mode != browse || m.current().S.ID != "hostname" {
		t.Fatalf("click on result: mode=%d id=%s", m.mode, m.current().S.ID)
	}
}

func TestEveryScreenFitsTheTerminal(t *testing.T) {
	m := testModel(t)
	m.pending["hostname"] = core.Edit{ID: "hostname", Value: "new"}
	screens := map[string]model{"browse": m, "help": keys(m, "?"), "search": keys(m, "/x"), "review": keys(m, "a")}
	pw := m
	pw.mode, pw.pwErr = password, "That password was not accepted."
	screens["password"] = pw
	ap := m
	ap.mode, ap.log = applied, []string{"==> write /etc/hostname", "==> check: sshd -t", "Rolling back.", "", "Check failed"}
	ap.exitCode = 1
	screens["applied"] = ap
	for name, s := range screens {
		lines := strings.Split(s.View(), "\n")
		if len(lines) != m.h {
			t.Errorf("%s: %d lines, want %d", name, len(lines), m.h)
		}
		for i, l := range lines {
			if width(l) > m.w {
				t.Errorf("%s: line %d is %d wide", name, i, width(l))
			}
		}
	}
	if v := screens["applied"].View(); !strings.Contains(v, "! check: sshd -t") || !strings.Contains(v, "+ write /etc/hostname") {
		t.Errorf("failed step not marked:\n%s", v)
	}
}

func TestHelpThenSearch(t *testing.T) {
	m := keys(testModel(t), "?")
	if m.mode != help {
		t.Fatal("no help")
	}
	m = keys(m, "x")
	if m.mode != browse {
		t.Fatalf("mode %d after closing help", m.mode)
	}
	m = keys(m, "/swap")
	if m.mode != search || m.current() == nil || m.current().S.ID != "sysctl.swappiness" {
		t.Fatalf("mode %d filter %q", m.mode, m.filter)
	}
}
