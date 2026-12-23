package core

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
)

// FS is the read-only view of the system that backends work against.
type FS interface {
	ReadFile(path string) ([]byte, error)
	Readlink(path string) (string, error)
	Exists(path string) bool // true for dangling symlinks too
	ReadDir(path string) ([]string, error)
}

// Disk reads the real filesystem, optionally under a sandbox root.
type Disk struct{ Root string }

func (d Disk) Real(p string) string {
	if d.Root == "" {
		return p
	}
	return filepath.Join(d.Root, p)
}

func (d Disk) ReadFile(p string) ([]byte, error) { return os.ReadFile(d.Real(p)) }
func (d Disk) Readlink(p string) (string, error) { return os.Readlink(d.Real(p)) }
func (d Disk) Exists(p string) bool              { _, err := os.Lstat(d.Real(p)); return err == nil }
func (d Disk) ReadDir(p string) ([]string, error) {
	ents, err := os.ReadDir(d.Real(p))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names, nil
}

type ChangeKind int

const (
	WriteFile ChangeKind = iota
	Symlink
	Remove
)

// Change is one pending filesystem operation.
type Change struct {
	Path   string
	Kind   ChangeKind
	Data   []byte // WriteFile
	Target string // Symlink
}

// Overlay records writes on top of a base FS without touching it, so several
// edits to the same file compose and the result can be diffed before applying.
type Overlay struct {
	Base  FS
	ch    map[string]*Change
	order []string
}

func NewOverlay(base FS) *Overlay { return &Overlay{Base: base, ch: map[string]*Change{}} }

func (o *Overlay) set(c *Change) {
	if _, ok := o.ch[c.Path]; !ok {
		o.order = append(o.order, c.Path)
	}
	o.ch[c.Path] = c
}

func (o *Overlay) WriteFile(p string, data []byte) {
	o.set(&Change{Path: p, Kind: WriteFile, Data: data})
}
func (o *Overlay) Symlink(target, p string) { o.set(&Change{Path: p, Kind: Symlink, Target: target}) }
func (o *Overlay) Remove(p string)          { o.set(&Change{Path: p, Kind: Remove}) }

func (o *Overlay) ReadFile(p string) ([]byte, error) {
	if c, ok := o.ch[p]; ok {
		switch c.Kind {
		case WriteFile:
			return c.Data, nil
		case Remove:
			return nil, os.ErrNotExist
		}
	}
	return o.Base.ReadFile(p)
}

func (o *Overlay) Readlink(p string) (string, error) {
	if c, ok := o.ch[p]; ok {
		switch c.Kind {
		case Symlink:
			return c.Target, nil
		case Remove:
			return "", os.ErrNotExist
		case WriteFile:
			return "", os.ErrInvalid
		}
	}
	return o.Base.Readlink(p)
}

func (o *Overlay) Exists(p string) bool {
	if c, ok := o.ch[p]; ok {
		return c.Kind != Remove
	}
	return o.Base.Exists(p)
}

func (o *Overlay) ReadDir(p string) ([]string, error) { return o.Base.ReadDir(p) }

// Changes returns the recorded operations, in first-touched order, dropping
// any that would leave the base unchanged.
func (o *Overlay) Changes() []Change {
	var out []Change
	for _, p := range o.order {
		c := o.ch[p]
		switch c.Kind {
		case WriteFile:
			if old, err := o.Base.ReadFile(p); err == nil && bytes.Equal(old, c.Data) {
				continue
			}
		case Symlink:
			if old, err := o.Base.Readlink(p); err == nil && old == c.Target {
				continue
			}
		case Remove:
			if !o.Base.Exists(p) {
				continue
			}
		}
		out = append(out, *c)
	}
	return out
}
