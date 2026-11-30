# lzp

A very minimal TUI and CLI for finding and jumping between your Pi sessions in tmux.

## Install

```sh
go install .                         # needs ~/go/bin on your PATH
cp lzp.ts ~/.pi/agent/extensions/    # adds /lzp to Pi, then /reload
```

## Use

### CLI

```sh
lzp ls            # Pi sessions open in this directory
lzp ls -a         # all open Pi sessions
lzp <n>           # jump to a session
```

### TUI

`lzp` in a terminal, or `/lzp` inside Pi for a popup.

| Key                     | Action                            |
| ----------------------- | --------------------------------- |
| `j` `k`                 | Move                              |
| `1` `2`, `h` `l`, `Tab` | Projects / Sessions               |
| `[` `]`                 | Open / All                        |
| `Enter`                 | Jump to the session, or resume it |
| `/`                     | Filter (`Esc` clears)             |
| `q`                     | Quit                              |

`R` running, `W` waiting, blank not open.

A closed session resumes in the current pane from `lzp`, and in a new tmux window from `/lzp`.

Theme: `~/.config/lzp/theme.json`, Keys: `activeBorder` `inactiveBorder` `filterBorder` `selectedBg` `inactiveSelectedBg` `accent` `running` `waiting` `project` `age`.
