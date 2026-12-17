package tui

import (
	"image/color"

	"charm.land/lipgloss/v2"

	"github.com/floatpane/matcha/theme"
)

// inboxStyleSet holds the styles the mail screen draws its text with. They
// are built from the design tokens, which change while the program runs
// (the terminal reports its background, the user switches themes), so
// RebuildStyles rebuilds them through rebuildInboxStyles; every row of
// every frame shares them instead of building its own.
type inboxStyleSet struct {
	// unread and read draw the sender of a row, unreadSubject and
	// readSubject its subject, unreadDate and readDate its date. The three
	// get their own tone so a row reads at a glance: the sender in full
	// text color (accent when unread), the subject in the theme's dim text
	// color, the date in its muted one.
	unread, read, unreadSubject, readSubject, unreadDate, readDate lipgloss.Style
	// account draws the account column of the ALL tab.
	account lipgloss.Style
	// muted draws secondary text: idle tabs, the empty and loading states,
	// the footer status, the overlays' notes.
	muted lipgloss.Style
	// accent draws accent text: the active folder's unread count, the busy
	// glyph; activeTab the label of the selected account tab.
	accent, activeTab lipgloss.Style
	// folderUnread and folderRead draw folder names, folderCount the
	// unread counts of folders and account tabs.
	folderUnread, folderRead, folderCount lipgloss.Style
	// unreadMark and visualMark are the marks drawn in a row's second cell
	// for an unread email and a row picked in visual mode.
	unreadMark, visualMark string
}

// inboxStyles are the styles the mail screen draws with.
var inboxStyles = buildInboxStyles()

// buildInboxStyles derives the mail screen's styles from the current tokens.
func buildInboxStyles() inboxStyleSet {
	mark := lipgloss.NewStyle().Foreground(ui.Accent)
	subject := themeColorOr(theme.ActiveTheme.DimText, ui.FgMuted)
	date := themeColorOr(theme.ActiveTheme.MutedText, ui.FgFaint)
	return inboxStyleSet{
		unread:        lipgloss.NewStyle().Foreground(ui.AccentStrong).Bold(true),
		read:          lipgloss.NewStyle().Foreground(ui.Fg),
		unreadSubject: lipgloss.NewStyle().Foreground(subject).Bold(true),
		readSubject:   lipgloss.NewStyle().Foreground(subject),
		unreadDate:    lipgloss.NewStyle().Foreground(date),
		readDate:      lipgloss.NewStyle().Foreground(date),
		account:       lipgloss.NewStyle().Foreground(ui.FgFaint),
		muted:         lipgloss.NewStyle().Foreground(ui.FgMuted),
		accent:        lipgloss.NewStyle().Foreground(ui.AccentStrong),
		activeTab:     lipgloss.NewStyle().Foreground(ui.AccentStrong).Bold(true),
		folderUnread:  lipgloss.NewStyle().Foreground(ui.Fg).Bold(true),
		folderRead:    lipgloss.NewStyle().Foreground(ui.FgMuted),
		folderCount:   lipgloss.NewStyle().Foreground(ui.FgFaint),
		unreadMark:    mark.Render(inboxUnreadGlyph),
		visualMark:    mark.Render(inboxVisualGlyph),
	}
}

// rebuildInboxStyles rebuilds the mail screen's styles from the tokens.
// RebuildStyles calls it once the tokens are rebuilt.
func rebuildInboxStyles() {
	inboxStyles = buildInboxStyles()
}

// themeColorOr returns the theme's color c, or fallback when the theme
// leaves it unset.
func themeColorOr(c, fallback color.Color) color.Color {
	if c == nil {
		return fallback
	}
	if _, none := c.(lipgloss.NoColor); none {
		return fallback
	}
	return c
}
