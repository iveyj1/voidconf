package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Edit is a requested change to one setting.
type Edit struct {
	ID    string
	Value string
	Unset bool // return to the default by commenting the line out
}

// Action is one activation step.
type Action struct {
	Level int    // 1 run/reload, 2 restart, 3 relogin, 4 reboot
	Cmd   string // empty: a person has to do it
	Desc  string
}

const (
	LevelRun = iota + 1
	LevelRestart
	LevelRelogin
	LevelReboot
)

func parseAction(spec string) (Action, error) {
	kind, arg, _ := strings.Cut(spec, ":")
	svc := func(verb string, level int) (Action, error) {
		if arg == "" {
			return Action{}, fmt.Errorf("activate %q: missing service name", spec)
		}
		q := shQuote("/var/service/" + arg)
		return Action{level, fmt.Sprintf("[ ! -e %s ] || sv %s %s", q, verb, shQuote(arg)),
			fmt.Sprintf("%s service %s (if enabled)", verb, arg)}, nil
	}
	switch kind {
	case "none":
		return Action{}, nil
	case "run":
		if arg == "" {
			return Action{}, fmt.Errorf("activate %q: missing command", spec)
		}
		return Action{LevelRun, arg, "run: " + arg}, nil
	case "reload":
		return svc("reload", LevelRun)
	case "restart":
		return svc("restart", LevelRestart)
	case "relogin":
		return Action{LevelRelogin, "", "log out and back in"}, nil
	case "reboot":
		return Action{LevelReboot, "", "reboot"}, nil
	}
	return Action{}, fmt.Errorf("unknown activate %q", spec)
}

// Plan is the full consequence of a set of edits: file operations, checks,
// and activation steps, ready to preview and then run.
type Plan struct {
	Changes  []Change
	Diffs    [][]string // one per change
	Validate []string
	Actions  []Action // ordered mildest first, deduplicated
}

func (p *Plan) Empty() bool { return len(p.Changes) == 0 }

// NeedsReboot / NeedsRelogin report manual steps left after applying.
func (p *Plan) NeedsReboot() bool  { return p.has(LevelReboot) }
func (p *Plan) NeedsRelogin() bool { return p.has(LevelRelogin) }
func (p *Plan) has(level int) bool {
	for _, a := range p.Actions {
		if a.Level == level {
			return true
		}
	}
	return false
}

// BuildPlan applies edits to an overlay of base and collects what follows.
func BuildPlan(reg *Registry, base FS, edits []Edit) (*Plan, error) {
	o := NewOverlay(base)
	p := &Plan{}
	seenV, seenA := map[string]bool{}, map[string]bool{}
	for _, e := range edits {
		s := reg.Get(e.ID)
		if s == nil {
			return nil, fmt.Errorf("unknown setting %q", e.ID)
		}
		before := len(o.Changes())
		beforeSig := sig(o)
		if e.Unset {
			if err := Unset(o, s.Primary()); err != nil {
				return nil, fmt.Errorf("%s: %w", s.ID, err)
			}
		} else {
			if err := s.Check(e.Value); err != nil {
				return nil, fmt.Errorf("%s: %w", s.ID, err)
			}
			if err := Write(o, s.Primary(), e.Value); err != nil {
				return nil, fmt.Errorf("%s: %w", s.ID, err)
			}
			// Keep other copies of the same fact in step.
			for _, t := range s.Also {
				if t.Sync != "always" && !Read(o, t).Set {
					continue
				}
				if err := Write(o, t, e.Value); err != nil {
					return nil, fmt.Errorf("%s: %w", s.ID, err)
				}
			}
		}
		if len(o.Changes()) == before && sig(o) == beforeSig {
			continue // nothing actually changed; no activation needed
		}
		if s.Validate != "" && !seenV[s.Validate] {
			seenV[s.Validate] = true
			p.Validate = append(p.Validate, s.Validate)
		}
		for _, spec := range s.Activate {
			a, _ := parseAction(spec)
			if a.Level > 0 && !seenA[a.Desc] {
				seenA[a.Desc] = true
				p.Actions = append(p.Actions, a)
			}
		}
	}
	sort.SliceStable(p.Actions, func(i, j int) bool { return p.Actions[i].Level < p.Actions[j].Level })
	p.Changes = o.Changes()
	for _, c := range p.Changes {
		p.Diffs = append(p.Diffs, describe(base, c))
	}
	return p, nil
}

// sig fingerprints the overlay's effective changes so a no-op edit is detectable.
func sig(o *Overlay) string {
	var b strings.Builder
	for _, c := range o.Changes() {
		fmt.Fprintf(&b, "%s\x00%d\x00%s\x00%s\x00", c.Path, c.Kind, c.Target, c.Data)
	}
	return b.String()
}

func describe(base FS, c Change) []string {
	switch c.Kind {
	case Symlink:
		out := []string{}
		if old, err := base.Readlink(c.Path); err == nil {
			out = append(out, "-"+c.Path+" -> "+old)
		}
		return append(out, "+"+c.Path+" -> "+c.Target)
	case Remove:
		old, _ := base.Readlink(c.Path)
		return []string{"-" + c.Path + " -> " + old}
	}
	old, err := base.ReadFile(c.Path)
	if errors.Is(err, os.ErrNotExist) {
		out := []string{"(new file)"}
		for _, l := range splitLines(c.Data) {
			out = append(out, "+"+l)
		}
		return out
	}
	return diffLines(splitLines(old), splitLines(c.Data), 2)
}

// diffLines is a small LCS diff with ctx lines of context; "@" lines separate hunks.
func diffLines(a, b []string, ctx int) []string {
	n, m := len(a), len(b)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	type op struct {
		tag  byte
		text string
		line int // line number in a (or where it would go)
	}
	var ops []op
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && a[i] == b[j]:
			ops = append(ops, op{' ', a[i], i + 1})
			i, j = i+1, j+1
		case i < n && (j == m || lcs[i+1][j] >= lcs[i][j+1]):
			ops = append(ops, op{'-', a[i], i + 1})
			i++
		default:
			ops = append(ops, op{'+', b[j], i + 1})
			j++
		}
	}
	keep := make([]bool, len(ops))
	for k, o := range ops {
		if o.tag != ' ' {
			for d := max(0, k-ctx); d <= min(len(ops)-1, k+ctx); d++ {
				keep[d] = true
			}
		}
	}
	var out []string
	for k, o := range ops {
		if !keep[k] {
			continue
		}
		if k == 0 || !keep[k-1] {
			out = append(out, fmt.Sprintf("@ line %d", o.line))
		}
		out = append(out, string(o.tag)+o.text)
	}
	return out
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// ScriptOpts controls how a plan is turned into a shell script.
type ScriptOpts struct {
	Root   string // sandbox root, "" for the real system
	NoExec bool   // print validation/activation commands instead of running them
	Stamp  string // backup directory name; defaults to the current time
}

const scriptPrelude = `#!/bin/sh
# Generated by voidconf. Exit: 0 applied, 1 failed and rolled back,
# 2 applied but an activation step failed.
pause=${1:-}
say() { printf '%s\n' "$*"; }
# save/undo take the real path and its name inside the backup directory.
save() {
	if [ -e "$1" ] || [ -L "$1" ]; then
		mkdir -p "$bk$(dirname "$2")" && cp -Pp "$1" "$bk$2"
	else
		mkdir -p "$bk" && printf '%s\n' "$2" >> "$bk/.created"
	fi
}
put() {
	save "$2" "$3" || return 1
	d=$2
	[ -L "$d" ] && d=$(readlink -f "$d")
	mkdir -p "$(dirname "$d")" || return 1
	if [ -e "$d" ]; then
		cp -p "$d" "$d.voidconf-new" && cat "$1" > "$d.voidconf-new" && mv -f "$d.voidconf-new" "$d"
	else
		install -m 644 "$1" "$d"
	fi
}
link() { save "$2" "$3" && ln -sfn "$1" "$2"; }
drop() { save "$1" "$2" && rm -f "$1"; }
undo() {
	if [ -e "$bk$2" ] || [ -L "$bk$2" ]; then
		rm -f "$1"; cp -Pp "$bk$2" "$1"
	elif [ -f "$bk/.created" ] && grep -qxF "$2" "$bk/.created"; then
		rm -f "$1"
	fi
}
finish() {
	say ""; say "$2"
	if [ "$pause" = pause ]; then printf 'Press Enter to continue. '; read -r _; fi
	exit "$1"
}
`

// WriteScript stages new file contents in dir and writes the script that
// installs them (with backups), validates, rolls back on failure, and
// activates. The same script serves the real system (under sudo) and a sandbox.
func (p *Plan) WriteScript(dir string, opt ScriptOpts) (string, error) {
	d := Disk{Root: opt.Root}
	if opt.Stamp == "" {
		opt.Stamp = time.Now().Format("20060102-150405")
	}
	var b strings.Builder
	b.WriteString(scriptPrelude)
	fmt.Fprintf(&b, "bk=%s\n", shQuote(d.Real("/var/backups/voidconf/"+opt.Stamp)))
	b.WriteString("n=1; b=$bk; while [ -e \"$bk\" ]; do n=$((n+1)); bk=$b.$n; done\n")
	b.WriteString("rollback() {\n\tsay 'Rolling back.'\n")
	for i := len(p.Changes) - 1; i >= 0; i-- {
		fmt.Fprintf(&b, "\tundo %s %s\n", shQuote(d.Real(p.Changes[i].Path)), shQuote(p.Changes[i].Path))
	}
	b.WriteString("}\n\n")

	for i, c := range p.Changes {
		dst := shQuote(d.Real(c.Path)) + " " + shQuote(c.Path)
		var cmd, what string
		switch c.Kind {
		case WriteFile:
			staged := filepath.Join(dir, fmt.Sprintf("%d.new", i))
			if err := os.WriteFile(staged, c.Data, 0o600); err != nil {
				return "", err
			}
			cmd, what = fmt.Sprintf("put %s %s", shQuote(staged), dst), "write "+c.Path
		case Symlink:
			cmd, what = fmt.Sprintf("link %s %s", shQuote(c.Target), dst), "link "+c.Path+" -> "+c.Target
		case Remove:
			cmd, what = "drop "+dst, "remove "+c.Path
		}
		fmt.Fprintf(&b, "say %s\n%s || { rollback; finish 1 'Failed; nothing was changed.'; }\n", shQuote("==> "+what), cmd)
	}
	for _, v := range p.Validate {
		if opt.NoExec {
			fmt.Fprintf(&b, "say %s\n", shQuote("==> (sandbox, not run) check: "+v))
			continue
		}
		fmt.Fprintf(&b, "say %s\nsh -c %s || { rollback; finish 1 'Check failed; changes were rolled back.'; }\n",
			shQuote("==> check: "+v), shQuote(v))
	}
	b.WriteString("rc=0\n")
	for _, a := range p.Actions {
		switch {
		case a.Cmd == "":
		case opt.NoExec:
			fmt.Fprintf(&b, "say %s\n", shQuote("==> (sandbox, not run) "+a.Desc))
		default:
			fmt.Fprintf(&b, "say %s\nsh -c %s || { say '    ^ this step failed'; rc=2; }\n", shQuote("==> "+a.Desc), shQuote(a.Cmd))
		}
	}
	b.WriteString(`say "Backup of replaced files: $bk"` + "\n")
	b.WriteString("[ $rc -eq 0 ] && finish 0 'Applied.'\nfinish $rc 'Applied, but an activation step failed (see above).'\n")

	script := filepath.Join(dir, "apply.sh")
	return script, os.WriteFile(script, []byte(b.String()), 0o700)
}
