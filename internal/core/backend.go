package core

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// Target says where one copy of a setting lives.
type Target struct {
	Backend  string `toml:"backend"`  // shell | sysctl | sshd | file | symlink | service
	File     string `toml:"file"`     // file edited (service: the runsvdir)
	Key      string `toml:"key"`      // key inside the file (service: its name)
	Fallback string `toml:"fallback"` // read-only file consulted when File has no value
	Prefix   string `toml:"prefix"`   // symlink: target prefix; service: definitions dir
	Sync     string `toml:"sync"`     // secondary targets: "if-set" (default) | "always"
}

// Reading is what a target currently holds.
type Reading struct {
	Value  string
	Set    bool   // present in Target.File itself
	Source string // file the value came from
	Line   int    // 1-based, 0 when not applicable
	Count  int    // active definitions found in Source
	Nested bool   // the definition looks conditional (indented shell)
	Err    error
}

// ErrAmbiguous means the file cannot be edited safely by rule; use an editor.
type ErrAmbiguous struct{ File, Why string }

func (e *ErrAmbiguous) Error() string { return fmt.Sprintf("%s: %s", e.File, e.Why) }

var ErrUnsupported = errors.New("this setting cannot be unset")

const newFileHeader = "# Created by voidconf. Hand edits are preserved.\n"

// ---- line-oriented key/value files ----

type kvStyle struct {
	active   func(key string) *regexp.Regexp // groups: indent, rest
	template func(key string) *regexp.Regexp // a commented-out assignment
	parse    func(rest string) (val string, quoted bool, trailing string)
	format   func(key, val string, quoted bool) string
	first    bool           // first definition wins (else last)
	stop     *regexp.Regexp // stop scanning here (conditional sections)
	shell    bool
}

var kvStyles = map[string]kvStyle{
	"shell": {
		active: func(k string) *regexp.Regexp {
			return regexp.MustCompile(`^(\s*)(?:export\s+)?` + regexp.QuoteMeta(k) + `=(.*)$`)
		},
		template: func(k string) *regexp.Regexp { return regexp.MustCompile(`^#\s?` + regexp.QuoteMeta(k) + `=`) },
		parse:    parseShell,
		format: func(k, v string, quoted bool) string {
			if quoted || !shellBare.MatchString(v) {
				return k + `="` + shellEscape.Replace(v) + `"`
			}
			return k + "=" + v
		},
		shell: true,
	},
	"sysctl": {
		active: func(k string) *regexp.Regexp {
			return regexp.MustCompile(`^(\s*)` + regexp.QuoteMeta(k) + `\s*=\s*(.*)$`)
		},
		template: func(k string) *regexp.Regexp { return regexp.MustCompile(`^[#;]\s?` + regexp.QuoteMeta(k) + `\s*=`) },
		parse:    func(r string) (string, bool, string) { return strings.TrimSpace(r), false, "" },
		format:   func(k, v string, _ bool) string { return k + "=" + v },
	},
	"sshd": {
		active: func(k string) *regexp.Regexp {
			return regexp.MustCompile(`(?i)^(\s*)` + regexp.QuoteMeta(k) + `(?:\s*=\s*|\s+)(.*)$`)
		},
		template: func(k string) *regexp.Regexp {
			return regexp.MustCompile(`(?i)^#` + regexp.QuoteMeta(k) + `(?:\s*=\s*|\s+)\S`)
		},
		parse: func(r string) (string, bool, string) {
			r = strings.TrimSpace(r)
			if len(r) >= 2 && r[0] == '"' && r[len(r)-1] == '"' {
				return r[1 : len(r)-1], true, ""
			}
			return r, false, ""
		},
		format: func(k, v string, _ bool) string { return k + " " + v },
		first:  true,
		stop:   regexp.MustCompile(`(?i)^\s*Match\s`),
	},
}

var (
	shellBare   = regexp.MustCompile(`^[A-Za-z0-9_./:@%+,-]+$`)
	shellEscape = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`")
)

// parseShell reads the value of a simple shell assignment, returning whatever
// follows it on the line (usually a comment) so it can be kept on rewrite.
func parseShell(rest string) (string, bool, string) {
	if rest == "" {
		return "", false, ""
	}
	switch rest[0] {
	case '"':
		var b strings.Builder
		for i := 1; i < len(rest); i++ {
			switch rest[i] {
			case '\\':
				if i+1 < len(rest) {
					i++
					b.WriteByte(rest[i])
				}
			case '"':
				return b.String(), true, rest[i+1:]
			default:
				b.WriteByte(rest[i])
			}
		}
		return b.String(), true, ""
	case '\'':
		if j := strings.IndexByte(rest[1:], '\''); j >= 0 {
			return rest[1 : 1+j], true, rest[2+j:]
		}
		return rest[1:], true, ""
	}
	if j := strings.IndexAny(rest, " \t"); j >= 0 {
		return rest[:j], false, rest[j:]
	}
	return rest, false, ""
}

type kvHit struct {
	idx      int
	indent   string
	val      string
	quoted   bool
	trailing string
}

func splitLines(data []byte) []string {
	s := strings.TrimSuffix(string(data), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func joinLines(lines []string) []byte { return []byte(strings.Join(lines, "\n") + "\n") }

// kvScan finds active definitions and commented templates of key, and the
// index at which the unconditional part of the file ends.
func kvScan(lines []string, st kvStyle, key string) (hits []kvHit, templates []int, end int) {
	act, tmpl := st.active(key), st.template(key)
	end = len(lines)
	for i, l := range lines {
		if st.stop != nil && st.stop.MatchString(l) {
			end = i
			break
		}
		if m := act.FindStringSubmatch(l); m != nil {
			v, q, tr := st.parse(m[2])
			hits = append(hits, kvHit{i, m[1], v, q, tr})
		} else if tmpl.MatchString(l) {
			templates = append(templates, i)
		}
	}
	return
}

func pick[T any](xs []T, first bool) T {
	if first {
		return xs[0]
	}
	return xs[len(xs)-1]
}

func kvReadFile(fs FS, st kvStyle, file, key string) (Reading, bool) {
	data, err := fs.ReadFile(file)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Reading{}, false
		}
		return Reading{Err: err}, false
	}
	hits, _, _ := kvScan(splitLines(data), st, key)
	if len(hits) == 0 {
		return Reading{}, false
	}
	h := pick(hits, st.first)
	return Reading{Value: h.val, Source: file, Line: h.idx + 1, Count: len(hits),
		Nested: st.shell && h.indent != ""}, true
}

func kvRead(fs FS, st kvStyle, t Target) Reading {
	r, ok := kvReadFile(fs, st, t.File, t.Key)
	if ok {
		r.Set = true
		return r
	}
	if r.Err != nil || t.Fallback == "" {
		r.Source = t.File
		return r
	}
	if fr, ok := kvReadFile(fs, st, t.Fallback, t.Key); ok {
		return fr // Set stays false: the value is inherited, not ours
	}
	return Reading{Source: t.File}
}

// kvEditable loads the file and refuses when rule-based editing is unsafe.
func kvEditable(o *Overlay, st kvStyle, t Target) (lines []string, hits []kvHit, templates []int, end int, err error) {
	data, rerr := o.ReadFile(t.File)
	if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return nil, nil, nil, 0, rerr
	}
	if rerr != nil {
		data = []byte(newFileHeader)
	}
	lines = splitLines(data)
	hits, templates, end = kvScan(lines, st, t.Key)
	if len(hits) > 1 {
		err = &ErrAmbiguous{t.File, fmt.Sprintf("%s is defined %d times", t.Key, len(hits))}
	} else if len(hits) == 1 && st.shell && hits[0].indent != "" {
		err = &ErrAmbiguous{t.File, t.Key + " is set inside an indented block"}
	}
	return
}

func kvWrite(o *Overlay, st kvStyle, t Target, value string) error {
	lines, hits, templates, end, err := kvEditable(o, st, t)
	if err != nil {
		return err
	}
	switch {
	case len(hits) == 1:
		h := hits[0]
		lines[h.idx] = h.indent + st.format(t.Key, value, h.quoted) + h.trailing
	case len(templates) > 0:
		i := pick(templates, st.first)
		quoted := false
		if st.shell { // keep the template's quoting habit
			_, quoted, _ = st.parse(lines[i][strings.IndexByte(lines[i], '=')+1:])
		}
		lines[i] = st.format(t.Key, value, quoted)
	default:
		nl := st.format(t.Key, value, false)
		lines = append(lines[:end], append([]string{nl}, lines[end:]...)...)
	}
	o.WriteFile(t.File, joinLines(lines))
	return nil
}

func kvUnset(o *Overlay, st kvStyle, t Target) error {
	lines, hits, _, _, err := kvEditable(o, st, t)
	if err != nil {
		return err
	}
	if len(hits) == 0 {
		return nil
	}
	i := hits[0].idx
	lines[i] = "#" + strings.TrimLeft(lines[i], " \t")
	o.WriteFile(t.File, joinLines(lines))
	return nil
}

// ---- dispatch ----

const (
	ServiceOn  = "enabled"
	ServiceOff = "disabled"
)

func Read(fs FS, t Target) Reading {
	if st, ok := kvStyles[t.Backend]; ok {
		return kvRead(fs, st, t)
	}
	switch t.Backend {
	case "file":
		data, err := fs.ReadFile(t.File)
		if errors.Is(err, os.ErrNotExist) {
			return Reading{Source: t.File}
		} else if err != nil {
			return Reading{Source: t.File, Err: err}
		}
		v, _, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
		return Reading{Value: v, Set: v != "", Source: t.File, Line: 1, Count: 1}
	case "symlink":
		dst, err := fs.Readlink(t.File)
		if err != nil {
			if !fs.Exists(t.File) {
				return Reading{Source: t.File}
			}
			return Reading{Source: t.File, Err: fmt.Errorf("%s is not a symlink", t.File)}
		}
		if !strings.HasPrefix(dst, t.Prefix) {
			return Reading{Value: dst, Set: true, Source: t.File, Count: 1,
				Err: fmt.Errorf("%s points outside %s", t.File, t.Prefix)}
		}
		return Reading{Value: strings.TrimPrefix(dst, t.Prefix), Set: true, Source: t.File, Count: 1}
	case "service":
		v := ServiceOff
		if fs.Exists(t.File + "/" + t.Key) {
			v = ServiceOn
		}
		return Reading{Value: v, Set: true, Source: t.File + "/" + t.Key, Count: 1}
	}
	return Reading{Err: fmt.Errorf("unknown backend %q", t.Backend)}
}

func Write(o *Overlay, t Target, value string) error {
	if strings.ContainsAny(value, "\n\r") {
		return errors.New("value must be a single line")
	}
	if st, ok := kvStyles[t.Backend]; ok {
		return kvWrite(o, st, t, value)
	}
	switch t.Backend {
	case "file":
		o.WriteFile(t.File, []byte(value+"\n"))
	case "symlink":
		o.Symlink(t.Prefix+value, t.File)
	case "service":
		link := t.File + "/" + t.Key
		switch value {
		case ServiceOn:
			o.Symlink(t.Prefix+t.Key, link)
		case ServiceOff:
			o.Remove(link)
		default:
			return fmt.Errorf("service state must be %s or %s", ServiceOn, ServiceOff)
		}
	default:
		return fmt.Errorf("unknown backend %q", t.Backend)
	}
	return nil
}

func Unset(o *Overlay, t Target) error {
	if st, ok := kvStyles[t.Backend]; ok {
		return kvUnset(o, st, t)
	}
	return ErrUnsupported
}
