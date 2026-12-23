package core

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// App ties the registry to one filesystem view.
type App struct {
	Reg     *Registry
	Disk    Disk
	Sandbox bool // Disk.Root is a scratch copy: never run system commands
	States  map[string]*State
}

func NewApp(root string, registryDirs ...string) (*App, error) {
	a := &App{Disk: Disk{Root: root}, Sandbox: root != ""}
	reg, err := LoadRegistry(a.Disk, registryDirs...)
	if err != nil {
		return nil, err
	}
	a.Reg = reg
	a.Reload()
	return a, nil
}

func (a *App) Reload() { a.States = LoadStates(a.Reg, a.Disk) }

func (a *App) Plan(edits []Edit) (*Plan, error) { return BuildPlan(a.Reg, a.Disk, edits) }

// NeedsSudo reports whether applying has to go through sudo.
func (a *App) NeedsSudo() bool { return !a.Sandbox && os.Geteuid() != 0 }

// ApplyArgv stages the plan and returns the command line that carries it
// out, without any sudo prefix; call cleanup once it has run.
func (a *App) ApplyArgv(p *Plan, pause bool) (argv []string, cleanup func(), err error) {
	dir, err := os.MkdirTemp("", "voidconf-")
	if err != nil {
		return nil, nil, err
	}
	cleanup = func() { os.RemoveAll(dir) }
	script, err := p.WriteScript(dir, ScriptOpts{Root: a.Disk.Root, NoExec: a.Sandbox})
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	argv = []string{"sh", script}
	if pause {
		argv = append(argv, "pause")
	}
	return argv, cleanup, nil
}

// ApplyCmd is ApplyArgv as a command for a terminal, under sudo when needed
// (sudo may prompt there).
func (a *App) ApplyCmd(p *Plan, pause bool) (cmd *exec.Cmd, cleanup func(), err error) {
	args, cleanup, err := a.ApplyArgv(p, pause)
	if err != nil {
		return nil, nil, err
	}
	if a.NeedsSudo() {
		args = append([]string{"sudo", "--"}, args...)
	}
	return exec.Command(args[0], args[1:]...), cleanup, nil
}

// EditorCmd opens the file behind a setting, at its line when known.
// Root-owned files go through sudoedit so the editor itself runs unprivileged.
func (a *App) EditorCmd(st *State) *exec.Cmd {
	file, line := st.R.Source, st.R.Line
	if file == "" {
		file = st.S.File
	}
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
	}
	if line > 0 {
		editor = fmt.Sprintf("%s +%d", editor, line)
	}
	// The file may not exist yet (a drop-in nobody has written): make its
	// directory so the editor can create it. A failure stays on screen until
	// acknowledged instead of flashing past.
	const onFail = ` || { s=$?; printf '\nCould not edit %s. Press Enter to continue. ' "$3"; read -r _; exit $s; }`
	real := a.Disk.Real(file)
	if a.NeedsSudo() {
		return exec.Command("sh", "-c",
			`{ [ -d "$2" ] || sudo mkdir -p -- "$2"; } && SUDO_EDITOR="$1" sudoedit -- "$3"`+onFail,
			"sh", editor, filepath.Dir(real), real)
	}
	return exec.Command("sh", "-c", `mkdir -p -- "$2" && $1 "$3"`+onFail, "sh", editor, filepath.Dir(real), real)
}

// MakeSandbox copies every file the registry refers to into dir, so the tool
// can be tried with --root dir without touching the system.
func MakeSandbox(dir string, registryDirs ...string) error {
	reg, err := LoadRegistry(Disk{}, registryDirs...)
	if err != nil {
		return err
	}
	dst := Disk{Root: dir}
	copyOne := func(p string) error {
		if p == "" {
			return nil
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return nil // absent on this system; stays absent in the sandbox
		}
		to := dst.Real(p)
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		os.Remove(to)
		if fi.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(target, to)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil // unreadable without root; skip
		}
		return os.WriteFile(to, data, 0o644)
	}
	for _, s := range reg.All() {
		if s.Backend == "service" {
			if err := os.MkdirAll(dst.Real(s.Prefix+s.Key), 0o755); err != nil {
				return err
			}
			if err := os.MkdirAll(dst.Real(s.File), 0o755); err != nil {
				return err
			}
			if err := copyOne(s.File + "/" + s.Key); err != nil {
				return err
			}
			continue
		}
		for _, t := range append([]Target{s.Primary()}, s.Also...) {
			for _, p := range []string{t.File, t.Fallback} {
				if err := copyOne(p); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
