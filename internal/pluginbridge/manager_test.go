package pluginbridge

import (
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/fetcher"
	"github.com/floatpane/matcha/tui"
)

// Typing a list filter must not trigger plugin keybindings: a plugin bound to
// "u" would otherwise swallow the u in a search like "resolve studio".
func TestIsInboxTypingWhileFiltering(t *testing.T) {
	accounts := []config.Account{{ID: "a", Email: "test@example.com"}}
	inbox := tui.NewInbox([]fetcher.Email{{UID: 1, Subject: "Test", AccountID: "a"}}, accounts)
	m := &Manager{}

	if m.IsInboxTyping(inbox) {
		t.Fatal("inbox reported typing before a filter was started")
	}
	model, _ := inbox.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	if !m.IsInboxTyping(model) {
		t.Fatal("inbox not reported as typing while filtering")
	}
}
