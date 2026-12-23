package core

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, root, path, content string) {
	t.Helper()
	p := filepath.Join(root, path)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, root, path string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// edit runs one Write against a file's content and returns the new content.
func edit(t *testing.T, backend, content, key, value string) (string, error) {
	t.Helper()
	root := t.TempDir()
	write(t, root, "/f", content)
	o := NewOverlay(Disk{Root: root})
	if err := Write(o, Target{Backend: backend, File: "/f", Key: key}, value); err != nil {
		return "", err
	}
	out, _ := o.ReadFile("/f")
	return string(out), nil
}

func TestKVWrite(t *testing.T) {
	cases := []struct{ name, backend, in, key, val, want string }{
		{"replace keeps comment and quoting", "shell", "A=1\nFONT=\"x\" # note\n", "FONT", "y", "A=1\nFONT=\"y\" # note\n"},
		{"bare stays bare", "shell", "KEYMAP=us\n", "KEYMAP", "uk", "KEYMAP=uk\n"},
		{"quotes when needed", "shell", "K=a\n", "K", "a b $c", "K=\"a b \\$c\"\n"},
		{"uncomments template", "shell", "# doc\n#TZ=\"UTC\"\nB=2\n", "TZ", "CET", "# doc\nTZ=\"CET\"\nB=2\n"},
		{"prose is not a template", "shell", "# FONT is nice\n", "FONT", "x", "# FONT is nice\nFONT=x\n"},
		{"appends", "sysctl", "a.b = 1\n", "c.d", "2", "a.b = 1\nc.d=2\n"},
		{"sysctl replace", "sysctl", "vm.swappiness = 60\n", "vm.swappiness", "10", "vm.swappiness=10\n"},
		{"sshd case-insensitive", "sshd", "port 22\n", "Port", "2222", "Port 2222\n"},
		{"sshd inserts before Match", "sshd", "X no\nMatch User bob\n  Port 9\n", "Port", "22", "X no\nPort 22\nMatch User bob\n  Port 9\n"},
	}
	for _, c := range cases {
		got, err := edit(t, c.backend, c.in, c.key, c.val)
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

func TestKVRefusesUnsafeEdits(t *testing.T) {
	var amb *ErrAmbiguous
	if _, err := edit(t, "shell", "A=1\nA=2\n", "A", "3"); !errors.As(err, &amb) {
		t.Errorf("duplicate key: got %v", err)
	}
	if _, err := edit(t, "shell", "if x; then\n  A=1\nfi\n", "A", "3"); !errors.As(err, &amb) {
		t.Errorf("nested key: got %v", err)
	}
}

func TestKVReadPrecedenceAndFallback(t *testing.T) {
	root := t.TempDir()
	d := Disk{Root: root}
	write(t, root, "/sh", "A=1\nA='two words'\n")
	if r := Read(d, Target{Backend: "shell", File: "/sh", Key: "A"}); r.Value != "two words" || r.Count != 2 || r.Line != 2 {
		t.Errorf("shell last wins: %+v", r)
	}
	write(t, root, "/main", "Port 22\nMatch all\nX11Forwarding yes\n")
	tg := Target{Backend: "sshd", File: "/dropin", Fallback: "/main", Key: "Port"}
	if r := Read(d, tg); r.Value != "22" || r.Set || r.Source != "/main" {
		t.Errorf("fallback: %+v", r)
	}
	tg.Key = "X11Forwarding" // only inside a Match block: not a global value
	if r := Read(d, tg); r.Count != 0 {
		t.Errorf("Match block leaked: %+v", r)
	}
}

const testRegistry = `
topic = "T"
[[setting]]
id = "name"
type = "string"
backend = "file"
file = "/etc/hostname"
activate = ["reboot"]
  [[setting.also]]
  backend = "shell"
  file = "/etc/rc.conf"
  key = "HOSTNAME"
[[setting]]
id = "port"
type = "int"
max = 65535
backend = "sshd"
file = "/etc/ssh/d/x.conf"
key = "Port"
validate = "exit 3"
activate = ["run:touch SHOULD_NOT_RUN"]
[[setting]]
id = "svc"
type = "bool"
values = ["enabled", "disabled"]
backend = "service"
file = "/var/service"
prefix = "/etc/sv/"
key = "foo"
`

func testApp(t *testing.T) (*App, string) {
	t.Helper()
	root, regDir := t.TempDir(), t.TempDir()
	write(t, regDir, "t.toml", testRegistry)
	write(t, root, "/etc/hostname", "old\n")
	write(t, root, "/etc/rc.conf", "HOSTNAME=old\n")
	os.MkdirAll(filepath.Join(root, "var/service"), 0o755)
	os.Symlink("/etc/sv/foo", filepath.Join(root, "var/service/foo"))
	app, err := NewApp(root, regDir)
	if err != nil {
		t.Fatal(err)
	}
	return app, root
}

func runPlan(t *testing.T, app *App, noExec bool, edits ...Edit) (int, string) {
	t.Helper()
	plan, err := app.Plan(edits)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script, err := plan.WriteScript(dir, ScriptOpts{Root: app.Disk.Root, NoExec: noExec})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", script)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "SHOULD_NOT_RUN")); err == nil {
		t.Error("activation ran when it should not have")
	}
	return code, string(out)
}

func TestApplyKeepsCopiesInStep(t *testing.T) {
	app, root := testApp(t)
	if p := app.States["name"].Problems(); len(p) != 0 {
		t.Errorf("unexpected problems: %v", p)
	}
	code, out := runPlan(t, app, true, Edit{ID: "name", Value: "new"}, Edit{ID: "svc", Value: "disabled"})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if read(t, root, "/etc/hostname") != "new\n" || read(t, root, "/etc/rc.conf") != "HOSTNAME=new\n" {
		t.Error("hostname copies not both updated")
	}
	if _, err := os.Lstat(filepath.Join(root, "var/service/foo")); err == nil {
		t.Error("service link not removed")
	}
	bk, _ := filepath.Glob(filepath.Join(root, "var/backups/voidconf/*/etc/hostname"))
	if len(bk) != 1 || read(t, "", bk[0]) != "old\n" {
		t.Errorf("backup missing: %v", bk)
	}
}

func TestDriftIsReported(t *testing.T) {
	app, root := testApp(t)
	write(t, root, "/etc/rc.conf", "HOSTNAME=other\n")
	app.Reload()
	if p := app.States["name"].Problems(); len(p) != 1 || !strings.Contains(p[0], "other") {
		t.Errorf("drift not reported: %v", p)
	}
}

func TestFailedCheckRollsEverythingBack(t *testing.T) {
	app, root := testApp(t)
	code, out := runPlan(t, app, false,
		Edit{ID: "name", Value: "new"}, Edit{ID: "port", Value: "2222"}, Edit{ID: "svc", Value: "disabled"})
	if code != 1 {
		t.Fatalf("exit %d, want 1: %s", code, out)
	}
	if read(t, root, "/etc/hostname") != "old\n" || read(t, root, "/etc/rc.conf") != "HOSTNAME=old\n" {
		t.Error("files not restored")
	}
	if _, err := os.Stat(filepath.Join(root, "etc/ssh/d/x.conf")); err == nil {
		t.Error("new drop-in not removed")
	}
	if dst, _ := os.Readlink(filepath.Join(root, "var/service/foo")); dst != "/etc/sv/foo" {
		t.Error("service link not restored")
	}
}

func TestNoOpEditPlansNothing(t *testing.T) {
	app, _ := testApp(t)
	plan, err := app.Plan([]Edit{{ID: "name", Value: "old"}})
	if err != nil || !plan.Empty() || len(plan.Actions) != 0 {
		t.Errorf("plan = %+v, %v", plan, err)
	}
	if _, err := app.Plan([]Edit{{ID: "port", Value: "70000"}}); err == nil {
		t.Error("out-of-range value accepted")
	}
}
