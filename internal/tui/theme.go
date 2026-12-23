package tui

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// Theme is a palette using Rosé Pine's role names. Only foregrounds and the
// selection/badge backgrounds are painted; the terminal keeps its own
// background.
type Theme struct {
	Plain   bool // no palette: selection is reverse video
	Base    lipgloss.Color
	Overlay lipgloss.Color // selection background
	Muted   lipgloss.Color // borders, hints
	Subtle  lipgloss.Color // secondary text
	Text    lipgloss.Color
	Love    lipgloss.Color // errors, removals
	Gold    lipgloss.Color // unapplied changes
	Foam    lipgloss.Color // on, success, additions
	Iris    lipgloss.Color // accent, focus
}

var themes = map[string]Theme{
	"rose-pine": {Base: "#191724", Overlay: "#26233a", Muted: "#6e6a86", Subtle: "#908caa", Text: "#e0def4",
		Love: "#eb6f92", Gold: "#f6c177", Foam: "#9ccfd8", Iris: "#c4a7e7"},
	"rose-pine-moon": {Base: "#232136", Overlay: "#393552", Muted: "#6e6a86", Subtle: "#908caa", Text: "#e0def4",
		Love: "#eb6f92", Gold: "#f6c177", Foam: "#9ccfd8", Iris: "#c4a7e7"},
	"rose-pine-dawn": {Base: "#faf4ed", Overlay: "#f2e9e1", Muted: "#9893a5", Subtle: "#797593", Text: "#575279",
		Love: "#b4637a", Gold: "#ea9d34", Foam: "#56949f", Iris: "#907aa9"},
	// The terminal's own 16 colours, for terminals with a scheme already set.
	"terminal": {Plain: true, Base: "0", Muted: "8", Subtle: "7", Love: "1", Gold: "3", Foam: "6", Iris: "5"},
}

// ThemeNames lists the built-in themes.
func ThemeNames() []string {
	var out []string
	for n := range themes {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Glyphs is the set of symbols used; every set occupies the same cells.
type Glyphs struct {
	TL, TR, BL, BR, H, V string // box
	On, Off              string // booleans
	Edited, Warn, OK     string // row and status marks (one cell)
	Dot, Cursor          string
	App, Search, File    string // decorations; may be empty
	Then, Sandbox        string
	TopicIcons           bool
}

var glyphSets = map[string]Glyphs{
	"nerd": {TL: "╭", TR: "╮", BL: "╰", BR: "╯", H: "─", V: "│",
		On: "\uf205", Off: "\uf204", Edited: "\uf040", Warn: "\uf071", OK: "\uf00c",
		Dot: "●", Cursor: "▏", App: "\uf013 ", Search: "\uf002 ", File: "\uf0f6 ", Then: "\uf0e7 ", Sandbox: "\uf0c3 ",
		TopicIcons: true},
	"unicode": {TL: "╭", TR: "╮", BL: "╰", BR: "╯", H: "─", V: "│",
		On: "●", Off: "○", Edited: "•", Warn: "!", OK: "✓",
		Dot: "●", Cursor: "▏", Search: "/ ", Then: "→ "},
	// Safe on the Linux console and in any font.
	"ascii": {TL: "+", TR: "+", BL: "+", BR: "+", H: "-", V: "|",
		On: "[x]", Off: "[ ]", Edited: "*", Warn: "!", OK: "+",
		Dot: "*", Cursor: "_", Search: "/ ", Then: "> "},
}

type look struct {
	th Theme
	g  Glyphs

	text, subtle, muted, accent, love, gold, foam lipgloss.Style
	badge, badgeGold                              lipgloss.Style
}

var ui look

// sel gives a style the selection background.
func (l *look) sel(st lipgloss.Style, on bool) lipgloss.Style {
	switch {
	case !on:
		return st
	case l.th.Plain:
		return st.Reverse(true)
	}
	return st.Background(l.th.Overlay)
}

func setLook(opt Options) error {
	if opt.Theme == "" {
		opt.Theme = "rose-pine"
	}
	if opt.Icons == "" {
		opt.Icons = "nerd"
		if os.Getenv("TERM") == "linux" { // the bare console has no such font
			opt.Icons = "ascii"
		}
	}
	th, ok := themes[opt.Theme]
	if !ok {
		return fmt.Errorf("unknown theme %q (have: %s)", opt.Theme, strings.Join(ThemeNames(), ", "))
	}
	g, ok := glyphSets[opt.Icons]
	if !ok {
		return fmt.Errorf("unknown icon set %q (have: nerd, unicode, ascii)", opt.Icons)
	}
	fg := func(c lipgloss.Color) lipgloss.Style {
		if c == "" {
			return lipgloss.NewStyle()
		}
		return lipgloss.NewStyle().Foreground(c)
	}
	ui = look{th: th, g: g,
		text: fg(th.Text), subtle: fg(th.Subtle), muted: fg(th.Muted), accent: fg(th.Iris).Bold(true),
		love: fg(th.Love), gold: fg(th.Gold), foam: fg(th.Foam),
		badge:     lipgloss.NewStyle().Bold(true).Foreground(th.Base).Background(th.Iris),
		badgeGold: lipgloss.NewStyle().Bold(true).Foreground(th.Base).Background(th.Gold),
	}
	return nil
}
