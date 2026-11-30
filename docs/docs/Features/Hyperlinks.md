## Hyperlink Support (OSC 8)

Matcha supports OSC 8 hyperlinks for clickable links in the terminal.

**Supported Terminals:**
- Kitty, Ghostty, WezTerm, Alacritty, Foot
- iTerm2, Hyper, Warp
- VS Code integrated terminal
- GNOME Terminal, Tilix (VTE-based terminals)
- tmux, screen (when properly configured)

**Behavior:**
- **Smart Detection**: Automatically detects terminal capabilities.
- **Fallback Mode**: Shows plain text URLs in unsupported terminals.

## Opening links from the keyboard

Press `o` while reading an email to list its links in a picker. Type to filter
by link text or address, move with `↑`/`↓`, and press `enter` to open the
selected link: web links open in the system browser (`xdg-open` on Linux,
`open` on macOS), `mailto:` links start a new message in Matcha. Rebind it
with `open_link` in the `email` section of `keybinds.json`.
