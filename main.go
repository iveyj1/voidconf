// voidconf is a topic-organised configuration editor for a Void Linux system.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"voidconf/internal/core"
	"voidconf/internal/tui"
)

const usage = `usage: voidconf [--root DIR] [--registry DIR] [command]

With no command, opens the interactive editor.

commands:
  list                       show every setting and its current value
  set [-n] [-y] ID=VALUE...  change settings (-n: preview only, -y: don't ask)
  unset [-n] [-y] ID...      return settings to their defaults
  sandbox DIR                copy the files voidconf knows about into DIR,
                             to experiment with: voidconf --root DIR

options:
  --root DIR      work on a copy of the system under DIR; nothing is restarted
  --registry DIR  also load setting definitions (*.toml) from DIR
                  (/etc/voidconf.d is always loaded when it exists)
  --theme NAME    rose-pine (default), rose-pine-moon, rose-pine-dawn, or
                  terminal (your terminal's own 16 colours); or $VOIDCONF_THEME
  --icons SET     nerd (default), unicode, or ascii; or $VOIDCONF_ICONS
`

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "voidconf:", err)
		os.Exit(1)
	}
}

func run() error {
	fs := flag.NewFlagSet("voidconf", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	root := fs.String("root", "", "")
	regDir := fs.String("registry", "", "")
	theme := fs.String("theme", os.Getenv("VOIDCONF_THEME"), "")
	icons := fs.String("icons", os.Getenv("VOIDCONF_ICONS"), "")
	fs.Parse(os.Args[1:])

	dirs := []string{"/etc/voidconf.d"}
	if *regDir != "" {
		dirs = append(dirs, *regDir)
	}
	args := fs.Args()
	if len(args) > 0 && args[0] == "sandbox" {
		if len(args) != 2 {
			return errors.New("usage: voidconf sandbox DIR")
		}
		if err := core.MakeSandbox(args[1], dirs...); err != nil {
			return err
		}
		fmt.Printf("Sandbox ready. Try: voidconf --root %s\n", args[1])
		return nil
	}

	app, err := core.NewApp(*root, dirs...)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return tui.Run(app, tui.Options{Theme: *theme, Icons: *icons})
	}
	switch args[0] {
	case "list":
		list(app)
		return nil
	case "set", "unset":
		return change(app, args[0] == "unset", args[1:])
	}
	fs.Usage()
	return fmt.Errorf("unknown command %q", args[0])
}

func list(app *core.App) {
	for _, t := range app.Reg.Topics {
		fmt.Printf("%s\n", t.Name)
		for _, s := range t.Settings {
			st := app.States[s.ID]
			val, origin := st.Value()
			note := ""
			if origin != "set" {
				note = " (" + origin + ")"
			}
			fmt.Printf("  %-28s %s%s\n", s.ID, val, note)
			for _, p := range st.Problems() {
				fmt.Printf("  %-28s ! %s\n", "", p)
			}
		}
	}
}

func change(app *core.App, unset bool, args []string) error {
	fs := flag.NewFlagSet("set", flag.ExitOnError)
	dry := fs.Bool("n", false, "")
	yes := fs.Bool("y", false, "")
	fs.Parse(args)
	var edits []core.Edit
	for _, a := range fs.Args() {
		if unset {
			edits = append(edits, core.Edit{ID: a, Unset: true})
			continue
		}
		id, val, ok := strings.Cut(a, "=")
		if !ok {
			return fmt.Errorf("expected ID=VALUE, got %q", a)
		}
		edits = append(edits, core.Edit{ID: id, Value: val})
	}
	if len(edits) == 0 {
		return errors.New("nothing to change")
	}
	plan, err := app.Plan(edits)
	if err != nil {
		return err
	}
	if plan.Empty() {
		fmt.Println("Nothing to change.")
		return nil
	}
	for i, c := range plan.Changes {
		fmt.Println(c.Path)
		for _, l := range plan.Diffs[i] {
			fmt.Println("  " + l)
		}
	}
	for _, v := range plan.Validate {
		fmt.Println("check:", v)
	}
	for _, a := range plan.Actions {
		fmt.Println("then: ", a.Desc)
	}
	if *dry {
		return nil
	}
	if !*yes {
		fmt.Print("Apply? [y/N] ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return errors.New("cancelled")
		}
	}
	cmd, cleanup, err := app.ApplyCmd(plan, false)
	if err != nil {
		return err
	}
	defer cleanup()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			cleanup()
			os.Exit(ee.ExitCode())
		}
		return err
	}
	if plan.NeedsReboot() {
		fmt.Println("Reboot for all changes to take effect.")
	} else if plan.NeedsRelogin() {
		fmt.Println("Log out and back in for all changes to take effect.")
	}
	return nil
}
