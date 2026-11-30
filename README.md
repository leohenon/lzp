# lzp

A very simple TUI for finding and jumping between your Pi sessions in tmux.

## Install

```sh
go install .                         # 1. installs `lzp` to ~/go/bin, which must be on your PATH
cp lzp.ts ~/.pi/agent/extensions/    # 2. add /lzp to Pi, then /reload
```

## Use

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

Theme: `~/.config/lzp/theme.json`.
