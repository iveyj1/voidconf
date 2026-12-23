package core

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
)

//go:embed registry/*.toml
var builtin embed.FS

// Setting is one registry entry: what the item is, where it lives, and what
// has to happen for a change to take effect.
type Setting struct {
	ID         string   `toml:"id"`
	Label      string   `toml:"label"`
	Help       string   `toml:"help"`
	Type       string   `toml:"type"`        // bool | enum | int | string
	Options    []string `toml:"options"`     // enum
	OptionsCmd string   `toml:"options_cmd"` // enum: shell command, one option per line
	Values     []string `toml:"values"`      // bool: [true, false] spellings
	Min        *int     `toml:"min"`
	Max        *int     `toml:"max"`
	Pattern    string   `toml:"pattern"` // string: anchored regexp
	Default    string   `toml:"default"` // built-in default when unset

	Backend  string `toml:"backend"`
	File     string `toml:"file"`
	Key      string `toml:"key"`
	Fallback string `toml:"fallback"`
	Prefix   string `toml:"prefix"`

	Also     []Target `toml:"also"`     // other places holding the same fact
	Live     string   `toml:"live"`     // shell command printing the running value
	Validate string   `toml:"validate"` // run as root after writing; failure rolls back
	Activate []string `toml:"activate"` // none | run:CMD | reload:SVC | restart:SVC | relogin | reboot

	Topic string `toml:"-"`
	optMu sync.Mutex
	opts  []string
}

func (s *Setting) Primary() Target {
	return Target{Backend: s.Backend, File: s.File, Key: s.Key, Fallback: s.Fallback, Prefix: s.Prefix}
}

type generate struct {
	Kind    string   `toml:"kind"` // services
	Dir     string   `toml:"dir"`
	Enabled string   `toml:"enabled"`
	Exclude []string `toml:"exclude"`
}

type topicFile struct {
	Topic    string     `toml:"topic"`
	Order    int        `toml:"order"`
	Icon     string     `toml:"icon"` // Nerd Font glyph, optional
	Defaults Setting    `toml:"defaults"`
	Setting  []*Setting `toml:"setting"`
	Generate []generate `toml:"generate"`
}

type Topic struct {
	Name     string
	Icon     string
	Order    int
	Settings []*Setting
}

type Registry struct {
	Topics []*Topic
	byID   map[string]*Setting
}

func (r *Registry) Get(id string) *Setting { return r.byID[id] }

func (r *Registry) All() []*Setting {
	var out []*Setting
	for _, t := range r.Topics {
		out = append(out, t.Settings...)
	}
	return out
}

// LoadRegistry reads the built-in topic files, then any *.toml in extraDirs.
// A later setting with the same id replaces an earlier one.
func LoadRegistry(fsys FS, extraDirs ...string) (*Registry, error) {
	r := &Registry{byID: map[string]*Setting{}}
	topics := map[string]*Topic{}
	add := func(name string, data []byte) error {
		var tf topicFile
		if _, err := toml.Decode(string(data), &tf); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if tf.Topic == "" {
			return fmt.Errorf("%s: missing topic", name)
		}
		t := topics[tf.Topic]
		if t == nil {
			t = &Topic{Name: tf.Topic, Order: tf.Order}
			topics[tf.Topic] = t
			r.Topics = append(r.Topics, t)
		}
		if tf.Icon != "" {
			t.Icon = tf.Icon
		}
		for _, g := range tf.Generate {
			gen, err := g.settings(fsys)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			tf.Setting = append(tf.Setting, gen...)
		}
		for _, s := range tf.Setting {
			s.inherit(&tf.Defaults)
			s.Topic = tf.Topic
			if err := s.check(); err != nil {
				return fmt.Errorf("%s: setting %q: %w", name, s.ID, err)
			}
			if old := r.byID[s.ID]; old != nil {
				for _, ot := range r.Topics {
					for i, x := range ot.Settings {
						if x == old {
							ot.Settings = append(ot.Settings[:i], ot.Settings[i+1:]...)
							break
						}
					}
				}
			}
			r.byID[s.ID] = s
			t.Settings = append(t.Settings, s)
		}
		return nil
	}

	names, _ := fs.Glob(builtin, "registry/*.toml")
	for _, n := range names {
		data, _ := builtin.ReadFile(n)
		if err := add("builtin:"+path.Base(n), data); err != nil {
			return nil, err
		}
	}
	for _, dir := range extraDirs {
		files, _ := filepath.Glob(filepath.Join(dir, "*.toml"))
		sort.Strings(files)
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				return nil, err
			}
			if err := add(f, data); err != nil {
				return nil, err
			}
		}
	}
	sort.SliceStable(r.Topics, func(i, j int) bool { return r.Topics[i].Order < r.Topics[j].Order })
	return r, nil
}

func (s *Setting) inherit(d *Setting) {
	def := func(dst *string, v string) {
		if *dst == "" {
			*dst = v
		}
	}
	def(&s.Type, d.Type)
	def(&s.Backend, d.Backend)
	def(&s.File, d.File)
	def(&s.Fallback, d.Fallback)
	def(&s.Prefix, d.Prefix)
	def(&s.Validate, d.Validate)
	if s.Activate == nil {
		s.Activate = d.Activate
	}
	if s.Values == nil {
		s.Values = d.Values
	}
	def(&s.Label, s.ID)
	// {key} lets a topic-wide default refer to each setting's own key.
	s.Live = strings.ReplaceAll(firstNonEmpty(s.Live, d.Live), "{key}", s.Key)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (s *Setting) check() error {
	if s.ID == "" {
		return errors.New("missing id")
	}
	if s.File == "" {
		return errors.New("missing file")
	}
	targets := append([]Target{s.Primary()}, s.Also...)
	for _, t := range targets {
		_, kv := kvStyles[t.Backend]
		switch {
		case kv, t.Backend == "service":
			if t.Key == "" {
				return fmt.Errorf("backend %s needs a key", t.Backend)
			}
		case t.Backend == "file", t.Backend == "symlink":
		default:
			return fmt.Errorf("unknown backend %q", t.Backend)
		}
	}
	switch s.Type {
	case "bool":
		if len(s.Values) == 0 {
			s.Values = []string{"true", "false"}
		}
		if len(s.Values) != 2 {
			return errors.New("bool needs values = [true, false]")
		}
	case "enum":
		if len(s.Options) == 0 && s.OptionsCmd == "" {
			return errors.New("enum needs options or options_cmd")
		}
	case "int", "string":
	default:
		return fmt.Errorf("unknown type %q", s.Type)
	}
	if s.Pattern != "" {
		if _, err := regexp.Compile(s.Pattern); err != nil {
			return err
		}
	}
	for _, a := range s.Activate {
		if _, err := parseAction(a); err != nil {
			return err
		}
	}
	return nil
}

func (g generate) settings(fsys FS) ([]*Setting, error) {
	if g.Kind != "services" {
		return nil, fmt.Errorf("unknown generate kind %q", g.Kind)
	}
	names, err := fsys.ReadDir(g.Dir)
	if err != nil {
		return nil, nil // no runit here; just an empty topic
	}
	var out []*Setting
next:
	for _, n := range names {
		for _, pat := range g.Exclude {
			if ok, _ := path.Match(pat, n); ok {
				continue next
			}
		}
		out = append(out, &Setting{
			ID: "service." + n, Label: n, Type: "bool",
			Values:  []string{ServiceOn, ServiceOff},
			Backend: "service", File: g.Enabled, Key: n, Prefix: strings.TrimSuffix(g.Dir, "/") + "/",
			Help: "Whether runit supervises " + n + ". Enabling starts it within a few seconds; disabling stops it.",
		})
	}
	return out, nil
}

// OptionList returns the allowed values of an enum (running options_cmd once).
func (s *Setting) OptionList() []string {
	s.optMu.Lock()
	defer s.optMu.Unlock()
	if s.opts == nil {
		s.opts = s.Options
		if s.OptionsCmd != "" {
			if out, err := shOutput(s.OptionsCmd, 5*time.Second); err == nil {
				s.opts = append([]string{}, s.Options...)
				s.opts = append(s.opts, strings.Fields(out)...)
			}
		}
	}
	return s.opts
}

// Check validates a proposed value against the setting's type.
func (s *Setting) Check(v string) error {
	if strings.ContainsAny(v, "\n\r") {
		return errors.New("must be a single line")
	}
	switch s.Type {
	case "bool":
		if v != s.Values[0] && v != s.Values[1] {
			return fmt.Errorf("must be %s or %s", s.Values[0], s.Values[1])
		}
	case "enum":
		opts := s.OptionList()
		if len(opts) == 0 {
			return nil // list unavailable; don't block
		}
		for _, o := range opts {
			if o == v {
				return nil
			}
		}
		return fmt.Errorf("%q is not one of the allowed values", v)
	case "int":
		n, err := strconv.Atoi(v)
		if err != nil {
			return errors.New("must be a whole number")
		}
		if s.Min != nil && n < *s.Min {
			return fmt.Errorf("must be at least %d", *s.Min)
		}
		if s.Max != nil && n > *s.Max {
			return fmt.Errorf("must be at most %d", *s.Max)
		}
	case "string":
		if s.Pattern != "" && !regexp.MustCompile(`^(?:`+s.Pattern+`)$`).MatchString(v) {
			return fmt.Errorf("must match %s", s.Pattern)
		}
	}
	return nil
}

func shOutput(cmd string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "sh", "-c", cmd).Output()
	return strings.TrimSpace(string(out)), err
}
