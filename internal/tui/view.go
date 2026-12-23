package tui

import (
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"voidconf/internal/core"
)

// ---- text helpers ----

func width(s string) int { return lipgloss.Width(s) }

func clip(s string, w int) string {
	if w <= 0 {
		return ""
	}
	return ansi.Truncate(s, w, "…")
}

// fit clips or pads (possibly styled) text to exactly w cells.
func fit(s string, w int) string {
	s = clip(s, w)
	return s + strings.Repeat(" ", max(w-width(s), 0))
}

// window returns the slice bounds that keep sel visible in a list of n rows.
func window(sel, n, height int) (int, int) {
	if n <= height {
		return 0, n
	}
	start := min(max(sel-height/2, 0), n-height)
	return start, start + height
}

func wrap(s string, w int) []string {
	var out []string
	line := ""
	for _, word := range strings.Fields(s) {
		switch {
		case line == "":
			line = word
		case width(line)+1+width(word) > w:
			out = append(out, line)
			line = word
		default:
			line += " " + word
		}
	}
	if line != "" {
		out = append(out, line)
	}
	return out
}

// box frames body in a w x h panel with a title in the top edge and an
// optional note (scroll position) in the bottom edge.
func box(title string, body []string, w, h int, focus bool, foot string) []string {
	g, edge, name := ui.g, ui.muted, ui.subtle
	if focus {
		edge, name = ui.accent, ui.accent
	}
	inner := w - 4
	title = clip(title, inner-2)
	top := edge.Render(g.TL+g.H+" ") + name.Render(title) + edge.Render(" "+strings.Repeat(g.H, max(inner-width(title)-1, 0))+g.TR)
	bottom := g.BL + strings.Repeat(g.H, w-2) + g.BR
	if foot != "" && width(foot)+6 < w {
		bottom = g.BL + strings.Repeat(g.H, w-5-width(foot)) + " " + foot + " " + g.H + g.BR
	}
	out := []string{top}
	for i := 0; i < h-2; i++ {
		line := ""
		if i < len(body) {
			line = body[i]
		}
		out = append(out, edge.Render(g.V)+" "+fit(line, inner)+" "+edge.Render(g.V))
	}
	return append(out, edge.Render(bottom))
}

func position(start, end, n int) string {
	if end-start >= n {
		return ""
	}
	return fmt.Sprintf("%d-%d of %d", start+1, end, n)
}

// hints renders "key action" pairs, dropping those that do not fit.
func hints(w int, pairs ...string) string {
	out := " "
	for i := 0; i+1 < len(pairs); i += 2 {
		item := ui.accent.Render(pairs[i]) + " " + ui.muted.Render(pairs[i+1])
		if width(out)+width(item)+2 > w {
			break
		}
		out += item + "  "
	}
	return out
}

// ---- screens ----

type layout struct{ leftW, rightW, bodyH, detailH int }

// layout is shared by drawing and mouse hit-testing. The list panels start
// on screen row 1; their first content row is row 2.
func (m model) layout() layout {
	l := layout{detailH: 8}
	l.bodyH = m.h - 1 - l.detailH - 2
	for _, t := range m.app.Reg.Topics {
		l.leftW = max(l.leftW, width(t.Name))
	}
	l.leftW += 11 // frame, icon, change mark
	l.rightW = m.w - l.leftW
	return l
}

func (m model) View() string {
	if m.w == 0 {
		return ""
	}
	if m.w < 64 || m.h < 18 {
		return "voidconf needs a terminal of at least 64x18."
	}
	head := m.viewHeader() + "\n"
	switch m.mode {
	case review:
		return head + m.viewReview()
	case password:
		return head + m.viewPassword()
	case applying, applied:
		return head + m.viewApply()
	case help:
		return head + m.viewHelp()
	}

	lay := m.layout()
	left := box("Topics", m.viewTopics(lay.leftW-4), lay.leftW, lay.bodyH, !m.inList && m.mode == browse, "")
	var right []string
	topic := m.topic()
	switch m.mode {
	case pickEnum:
		shown := m.filtered()
		start, end := window(m.pi, len(shown), lay.bodyH-4)
		right = box(m.current().S.Label, m.viewPicker(lay.rightW-4, shown, start, end), lay.rightW, lay.bodyH, true,
			fmt.Sprintf("%d of %d", len(shown), len(m.opts)))
	case search:
		res := m.results()
		start, end := window(m.pi, len(res), lay.bodyH-4)
		body := append(m.filterLine(), m.rows(res, m.pi, true, lay.rightW-4, start, end, true)...)
		if len(res) == 0 {
			body = append(body, ui.muted.Render("No match."))
		}
		right = box("Search all settings", body, lay.rightW, lay.bodyH, true, fmt.Sprintf("%d found", len(res)))
	default:
		n := len(topic.Settings)
		start, end := window(m.si[m.ti], n, lay.bodyH-2)
		body := m.rows(topic.Settings, m.si[m.ti], m.inList, lay.rightW-4, start, end, false)
		if n == 0 {
			body = []string{ui.muted.Render("Nothing here on this system.")}
		}
		right = box(topic.Name, body, lay.rightW, lay.bodyH, m.inList && m.mode == browse, position(start, end, n))
	}

	var b strings.Builder
	b.WriteString(head)
	for i := range left {
		b.WriteString(left[i] + right[i] + "\n")
	}
	title := topic.Name
	if st := m.current(); st != nil {
		title = st.S.Label
	}
	for _, l := range box(title, m.viewDetail(m.w-4), m.w, lay.detailH, m.mode == editText, "") {
		b.WriteString(l + "\n")
	}

	g := ui.g
	switch {
	case m.mode == confirmQuit:
		b.WriteString(ui.gold.Render(fmt.Sprintf(" %s Discard %d unapplied change(s) and quit? [y/N]", g.Warn, len(m.pending))))
	case m.mode == askReboot:
		b.WriteString(ui.gold.Render(" " + g.OK + " Applied. A reboot is needed for it to take effect. Reboot now? [y/N]"))
	case m.status == "":
	case m.statusBad:
		b.WriteString(ui.love.Render(clip(" "+g.Warn+" "+m.status, m.w)))
	default:
		b.WriteString(ui.foam.Render(clip(" "+g.OK+" "+m.status, m.w)))
	}
	b.WriteString("\n")
	switch m.mode {
	case pickEnum:
		b.WriteString(hints(m.w, "type", "filter", "↑↓", "move", "enter", "choose", "esc", "cancel"))
	case search:
		b.WriteString(hints(m.w, "type", "filter", "↑↓", "move", "enter", "go to setting", "esc", "cancel"))
	case editText:
		b.WriteString(hints(m.w, "enter", "accept", "esc", "cancel"))
	default:
		b.WriteString(hints(m.w, "↑↓", "move", "enter", "change", "/", "search", "a", "apply", "e", "edit file",
			"?", "help", "q", "quit"))
	}
	return b.String()
}

func (m model) viewHeader() string {
	left := ui.badge.Render(" "+ui.g.App+"voidconf ") + " "
	if host, err := os.Hostname(); err == nil {
		left += ui.subtle.Render(host)
	}
	right := ""
	if n := len(m.pending); n > 0 {
		right += ui.gold.Render(fmt.Sprintf("%s %d unapplied ", ui.g.Dot, n))
	}
	if m.app.Sandbox {
		room := m.w - width(left) - width(right) - 16
		right += ui.badgeGold.Render(" " + ui.g.Sandbox + "SANDBOX " + clip(m.app.Disk.Root, max(room, 0)) + " ")
	}
	return left + strings.Repeat(" ", max(m.w-width(left)-width(right), 1)) + right
}

func (m model) viewTopics(w int) []string {
	var out []string
	for i, t := range m.app.Reg.Topics {
		changed := 0
		for _, s := range t.Settings {
			if _, ok := m.pending[s.ID]; ok {
				changed++
			}
		}
		cur := i == m.ti
		hot := cur && !m.inList
		name := ui.text
		if cur {
			name = ui.accent
		}
		icon := ""
		if ui.g.TopicIcons {
			icon = t.Icon
			if icon == "" {
				icon = " "
			}
			icon += " "
		}
		mark := " "
		if changed > 0 {
			mark = ui.g.Dot
		}
		label := fit(icon+t.Name, w-2)
		out = append(out, ui.sel(name, hot).Render(label)+ui.sel(ui.gold, hot).Render(" "+mark))
	}
	return out
}

// rows draws settings list[start:end]; sel is highlighted when focus is set.
// withTopic prefixes each row with its topic, for search results.
func (m model) rows(list []*core.Setting, sel int, focus bool, w, start, end int, withTopic bool) []string {
	labelW, topicW := 0, 0
	for _, s := range list {
		labelW = max(labelW, width(s.Label))
		topicW = max(topicW, width(s.Topic))
	}
	labelW = min(labelW, w/2)
	var out []string
	for i := start; i < end; i++ {
		s := list[i]
		st := m.app.States[s.ID]
		val, origin, queued := m.shownValue(st)
		hot := i == sel && focus
		seg := func(style lipgloss.Style, text string) string { return ui.sel(style, hot).Render(text) }

		row := seg(ui.text, "  ")
		switch {
		case queued:
			row = seg(ui.gold, ui.g.Edited+" ")
		case len(st.Problems()) > 0:
			row = seg(ui.love, ui.g.Warn+" ")
		}
		if withTopic {
			row += seg(ui.muted, fit(s.Topic, topicW)+"  ")
		}
		label := ui.text
		if i == sel {
			label = label.Bold(true)
		}
		row += seg(label, fit(s.Label, labelW)+"  ")

		valStyle := ui.text
		switch {
		case queued:
			valStyle = ui.gold
		case origin != "set":
			valStyle = ui.subtle
		}
		remark, remarkStyle := "", ui.muted
		switch origin {
		case "default":
			remark = "default"
		case "inherited":
			remark = "from main file"
		case "running":
			remark = "not configured"
		case "unset":
			val, remark = "", "not set"
		}
		if s.Type == "bool" && (val == s.Values[0] || val == s.Values[1]) {
			sw, word, swStyle := ui.g.Off, "off", ui.muted
			if val == s.Values[0] {
				sw, word, swStyle = ui.g.On, "on", ui.foam
			}
			if queued {
				swStyle = ui.gold
			}
			row += seg(swStyle, sw) + seg(valStyle, " "+fit(word, 3))
		} else {
			row += seg(valStyle, clip(val, w-width(row)-1))
		}
		// Services: what the process table says, next to what is configured.
		if st.Svc != nil {
			if st.Svc.Running {
				remark, remarkStyle = "running "+st.Svc.Short(), ui.foam
			} else {
				remark, remarkStyle = "down", ui.love
			}
		}
		if remark != "" && w-width(row) > width(remark)+2 {
			gap := "  "
			if val == "" {
				gap = ""
			}
			row += seg(remarkStyle, gap+remark)
		}
		row += seg(ui.text, strings.Repeat(" ", max(w-width(row), 0)))
		out = append(out, row)
	}
	return out
}

func (m model) filterLine() []string {
	return []string{ui.accent.Render(ui.g.Search) + ui.text.Render(m.filter) + ui.accent.Render(ui.g.Cursor), ""}
}

func (m model) viewPicker(w int, shown []string, start, end int) []string {
	cur, _, _ := m.shownValue(m.current())
	out := m.filterLine()
	markW := width(ui.g.OK) + 1
	for i := start; i < end; i++ {
		hot := i == m.pi
		mark := ""
		if shown[i] == cur {
			mark = ui.g.OK
		}
		out = append(out, ui.sel(ui.foam, hot).Render(fit(mark, markW))+ui.sel(ui.text, hot).Render(fit(shown[i], w-markW)))
	}
	if len(shown) == 0 {
		out = append(out, ui.muted.Render("No match."))
	}
	return out
}

func (m model) viewDetail(w int) []string {
	st := m.current()
	if st == nil {
		return nil
	}
	s := st.S
	var out []string
	if m.mode == editText {
		out = append(out, ui.accent.Render("New value: ")+m.input.View())
		if m.inputErr != "" {
			out = append(out, ui.love.Render(ui.g.Warn+" "+m.inputErr))
		}
	}
	for _, l := range wrap(s.Help, w) {
		out = append(out, ui.text.Render(l))
	}
	where := s.File
	if s.Backend == "service" {
		where += "/" + s.Key
	} else if s.Key != "" {
		where += "  " + s.Key
	}
	if st.R.Source != "" && st.R.Source != s.File && s.Backend != "service" {
		where += fmt.Sprintf("  (now from %s:%d)", st.R.Source, st.R.Line)
	}
	var acts []string
	for _, spec := range s.Activate {
		kind, arg, _ := strings.Cut(spec, ":")
		switch kind {
		case "run":
			acts = append(acts, "runs "+arg)
		case "reload", "restart":
			acts = append(acts, kind+"s "+arg)
		case "relogin":
			acts = append(acts, "needs re-login")
		case "reboot":
			acts = append(acts, "needs reboot")
		}
	}
	if len(acts) == 0 {
		acts = []string{"takes effect on save"}
	}
	out = append(out,
		ui.subtle.Render(clip(ui.g.File+where, w)),
		ui.subtle.Render(clip(ui.g.Then+"On apply: "+strings.Join(acts, ", then "), w)))
	if st.Svc != nil && st.Svc.Running {
		out = append(out, ui.foam.Render(fmt.Sprintf("%s Running for %s, pid %d", ui.g.Dot, st.Svc.Short(), st.Svc.PID)))
	}
	if e, ok := m.pending[s.ID]; ok {
		old, origin := st.Value()
		to := e.Value
		if e.Unset {
			to = "default"
		}
		if origin == "unset" {
			old = "(not set)"
		}
		out = append(out, ui.gold.Render(clip(fmt.Sprintf("%s Queued: %s → %s", ui.g.Edited, old, to), w)))
	}
	for _, p := range st.Problems() {
		out = append(out, ui.love.Render(clip(ui.g.Warn+" "+p, w)))
	}
	return out
}

func (m model) viewReview() string {
	p, w := m.plan, m.w-4
	var lines []string
	for i, c := range p.Changes {
		lines = append(lines, ui.accent.Render(clip(ui.g.File+c.Path, w)))
		for _, l := range p.Diffs[i] {
			text := clip("  "+l, w)
			switch {
			case strings.HasPrefix(l, "+"):
				text = ui.foam.Render(text)
			case strings.HasPrefix(l, "-"):
				text = ui.love.Render(text)
			case strings.HasPrefix(l, "@"), strings.HasPrefix(l, "("):
				text = ui.muted.Render(text)
			default:
				text = ui.subtle.Render(text)
			}
			lines = append(lines, text)
		}
		lines = append(lines, "")
	}
	skip := ""
	if m.app.Sandbox {
		skip = "  (sandbox: shown, not run)"
	}
	for _, v := range p.Validate {
		lines = append(lines, ui.text.Render(clip(ui.g.Then+"Check first: "+v, w))+ui.muted.Render(skip))
	}
	for _, a := range p.Actions {
		if a.Cmd != "" {
			lines = append(lines, ui.text.Render(clip(ui.g.Then+"Then: "+a.Desc, w))+ui.muted.Render(skip))
		} else {
			lines = append(lines, ui.gold.Render(clip(ui.g.Warn+" Afterwards you need to: "+a.Desc, w)))
		}
	}
	lines = append(lines, "", ui.muted.Render(clip("Replaced files are backed up under /var/backups/voidconf; a failed check restores them.", w)))
	if m.app.NeedsSudo() {
		lines = append(lines, ui.muted.Render("Root access is needed; you will be asked for your password if sudo has no session."))
	}

	h := m.h - 2
	scroll := min(m.scroll, max(len(lines)-(h-2), 0))
	end := min(scroll+h-2, len(lines))
	out := box("Review changes", lines[scroll:end], m.w, h, true, position(scroll, end, len(lines)))
	return strings.Join(out, "\n") + "\n" + hints(m.w, "enter", "apply", "esc", "back", "↑↓", "scroll")
}

func (m model) viewPassword() string {
	body := []string{
		ui.text.Render("Applying these changes needs root."),
		"",
		ui.accent.Render("Password for "+os.Getenv("USER")+": ") + m.pw.View(),
	}
	if m.pwErr != "" {
		body = append(body, "", ui.love.Render(ui.g.Warn+" "+m.pwErr))
	}
	out := box("sudo", body, m.w, 8, true, "")
	return strings.Join(out, "\n") + strings.Repeat("\n", m.h-10) + "\n" +
		hints(m.w, "enter", "continue", "esc", "back to review")
}

// viewApply shows the apply script's progress: one line per step, with the
// output of commands underneath.
func (m model) viewApply() string {
	w := m.w - 4
	running := m.mode == applying
	lastStep := -1
	for i, l := range m.log {
		if strings.HasPrefix(l, "==> ") {
			lastStep = i
		}
	}
	var lines []string
	for i, l := range m.log {
		step, isStep := strings.CutPrefix(l, "==> ")
		switch {
		case isStep:
			failed := false
			for _, next := range m.log[i+1:] {
				if strings.HasPrefix(next, "==> ") {
					break
				}
				failed = failed || strings.Contains(next, "this step failed") || strings.HasPrefix(next, "Rolling back")
			}
			switch {
			case failed:
				lines = append(lines, ui.love.Render(clip(ui.g.Warn+" "+step, w)))
			case running && i == lastStep:
				lines = append(lines, m.spin.View()+" "+ui.text.Render(clip(step, w-2)))
			default:
				lines = append(lines, ui.foam.Render(ui.g.OK)+" "+ui.text.Render(clip(step, w-2)))
			}
		case strings.HasPrefix(l, "Rolling back"), strings.Contains(l, "failed"), strings.HasPrefix(l, "Failed"):
			lines = append(lines, ui.love.Render(clip("  "+strings.TrimSpace(l), w)))
		case l == "Applied.":
			lines = append(lines, "", ui.foam.Render(ui.g.OK+" Applied."))
		case strings.TrimSpace(l) == "":
		default:
			lines = append(lines, ui.muted.Render(clip("  "+l, w)))
		}
	}
	if running && len(m.log) == 0 {
		lines = append(lines, m.spin.View()+" "+ui.text.Render("Starting"))
	}
	if !running && m.exitCode != 0 && m.exitCode != 1 && m.exitCode != 2 {
		lines = append(lines, ui.love.Render(clip(fmt.Sprintf("%s The apply step could not run: %v", ui.g.Warn, m.exitErr), w)))
	}
	h := m.h - 2
	start := max(len(lines)-(h-2), 0) // follow the tail
	title := "Applying"
	keys := hints(m.w, "", "working; please wait")
	if !running {
		title = "Finished"
		keys = hints(m.w, "enter", "continue")
	}
	out := box(title, lines[start:], m.w, h, true, "")
	return strings.Join(out, "\n") + "\n" + keys
}

func (m model) viewHelp() string {
	g := ui.g
	key := func(k, what string) string { return ui.accent.Render(fit(k, 16)) + ui.text.Render(what) }
	lines := []string{
		ui.subtle.Render("Keys"),
		key("↑ ↓  j k", "move; PgUp, PgDn, Home, End also work"),
		key("← →  h l  tab", "switch between topics and settings"),
		key("enter  space", "change the setting (toggles on/off settings)"),
		key("/", "search every topic at once"),
		key("d", "go back to the default (comments the line out)"),
		key("u", "drop the queued change on this setting"),
		key("a", "review all queued changes, then apply them"),
		key("e", "open the underlying file in your editor, at the right line"),
		key("r", "re-read everything from disk"),
		key("q", "quit"),
		"",
		ui.subtle.Render("Mouse"),
		key("click", "select; click the selected setting again to change it"),
		key("wheel", "move through the list under the pointer"),
		"",
		ui.subtle.Render("Marks"),
		ui.gold.Render(fit(g.Edited, 16)) + ui.text.Render("changed here, not applied yet"),
		ui.love.Render(fit(g.Warn, 16)) + ui.text.Render("needs attention; the detail pane says why"),
		ui.subtle.Render(fit("dim value", 16)) + ui.text.Render("not set in the file: a default or the current system value"),
		ui.foam.Render(fit("running 3d", 16)) + ui.text.Render("service is up, and for how long") +
			ui.text.Render("; ") + ui.love.Render("down") + ui.text.Render(" means enabled but not running"),
	}
	out := box("Help", lines, m.w, m.h-2, true, "")
	return strings.Join(out, "\n") + "\n" + hints(m.w, "any key", "close")
}
