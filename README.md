# voidconf

A terminal configuration editor for this Void Linux system. Settings are
grouped by topic; changes are queued, shown as a diff, then written and
activated in one step. System configuration only (no `~/.config`).

    make            # build ./voidconf
    make test
    make install    # to ~/.local/bin

## Use

    voidconf                      interactive editor
    voidconf list                 every setting and its current value
    voidconf set ID=VALUE ...     change from the command line (-n preview, -y no prompt)
    voidconf unset ID ...         comment the setting out (back to its default)

In the editor: arrows or `hjkl` to move, `enter` to change, `/` to search
every topic, `d` for default, `u` to drop a queued change, `e` to open the
underlying file at the right line (`sudoedit` for root-owned files), `a` to
review and apply, `?` for help. The mouse works too: click to select, click
the selected setting again to change it, wheel to scroll. (Hold Shift to
select text with the mouse.)

Run it as your own user. Applying generates one shell script and runs it
under `sudo`; progress is shown step by step in the TUI. If sudo has no
cached session, voidconf asks for your password itself and passes it to
`sudo -S` on standard input. The TUI and your editor never run as root.

The Services topic shows whether each enabled service is actually running
and for how long. That is read from `/proc` (each `runsv` supervisor and its
child), so it needs no root; it refreshes every few seconds.

### Look

    voidconf --theme rose-pine-moon --icons unicode

Themes: `rose-pine` (default), `rose-pine-moon`, `rose-pine-dawn`, and
`terminal`, which uses your terminal's own 16 colours. Icon sets: `nerd`
(default), `unicode`, `ascii` (chosen automatically on the Linux console).
`$VOIDCONF_THEME` and `$VOIDCONF_ICONS` set the defaults. A topic file can
carry `icon = "\uf108"` (a Nerd Font glyph) next to `topic`.

### Trying it safely

    voidconf sandbox /tmp/vc      copy the files voidconf knows about
    voidconf --root /tmp/vc       edit the copy

In a sandbox, files are really written (under the given directory) but checks
and activation commands are only shown.

## What applying does

1. Each replaced file or link is copied to `/var/backups/voidconf/<time>/`.
2. New contents are installed, keeping the old file's owner and mode.
3. Any check command (e.g. `sshd -t`) runs. If it fails, everything from
   this batch is restored and nothing is activated.
4. Activation steps run, mildest first, each once: commands, service
   reload/restart. A needed re-login is reported; a needed reboot is offered.

## How it handles awkward files

- Where the program supports drop-ins (sshd, sysctl), voidconf writes its
  own file and only reads the main one.
- Otherwise it edits the one line that sets the key, leaving the rest of the
  file alone. If there is no such line it un-comments a `#KEY=...` template,
  or appends.
- If a key is set more than once, or inside an indented shell block, it
  refuses to edit and points you at `e`.
- A fact stored in two places (host name, time zone) is written to both when
  the second copy is in use, and a disagreement is flagged with `!`.
- Where the running value can be queried (`sysctl`, `hostname`), a
  configured value that is not live yet is flagged too.

## Adding settings

Definitions are TOML, one file per topic, built in from
`internal/core/registry/` and also loaded from `/etc/voidconf.d/*.toml` and
`--registry DIR`. A later definition with the same `id` replaces an earlier
one.

```toml
topic = "Kernel tuning"
order = 30

[defaults]                      # applied to every setting in this file
backend = "sysctl"
file = "/etc/sysctl.d/90-voidconf.conf"
live = "sysctl -n {key}"
activate = ["run:sysctl -q -p /etc/sysctl.d/90-voidconf.conf"]

[[setting]]
id = "sysctl.swappiness"
label = "Swappiness"
help = "How readily the kernel swaps memory out."
type = "int"                    # bool | enum | int | string
min = 0
max = 200
key = "vm.swappiness"
```

| Field | Meaning |
|---|---|
| `backend` | `shell` (`KEY=value`), `sysctl` (`key = value`), `sshd` (`Key value`), `file` (whole file is the value), `symlink` (link target under `prefix`), `service` |
| `fallback` | file read, never written, when `file` has no value |
| `options`, `options_cmd` | enum choices; the command prints one per line |
| `values` | the two spellings of a bool, true first |
| `pattern`, `min`, `max`, `default` | validation and the built-in default |
| `[[setting.also]]` | another target holding the same fact (`sync = "always"` to write it even when unset there) |
| `live` | command printing the running value |
| `validate` | command run as root after writing; failure rolls back |
| `activate` | list of `run:CMD`, `reload:SVC`, `restart:SVC`, `relogin`, `reboot` |

`[[generate]] kind = "services"` produces one on/off setting per directory
in `/etc/sv`.
