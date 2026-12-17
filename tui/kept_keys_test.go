package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/fetcher"
)

// pressEmailKey sends a key to an email view and returns the message its
// command produces, or nil.
func pressEmailKey(t *testing.T, v *EmailView, code rune) tea.Msg {
	t.Helper()
	_, cmd := v.Update(tea.KeyPressMsg{Code: code, Text: string(code)})
	if cmd == nil {
		return nil
	}
	return cmd()
}

// n and p open the next and the previous email of the folder.
func TestEmailViewNextPrevKeys(t *testing.T) {
	setKeybinds(t, func(_ *config.KeybindsConfig) {})
	v := helpEmailView(fetcher.Email{Body: "hello"})
	if msg, ok := pressEmailKey(t, v, 'n').(NavigateEmailMsg); !ok || msg.Delta != 1 {
		t.Fatalf("n gave %#v, want NavigateEmailMsg{Delta: 1}", msg)
	}
	if msg, ok := pressEmailKey(t, v, 'p').(NavigateEmailMsg); !ok || msg.Delta != -1 {
		t.Fatalf("p gave %#v, want NavigateEmailMsg{Delta: -1}", msg)
	}
}

// The edit-draft key opens a draft from a drafts folder in the composer,
// and does nothing on other mail.
func TestEmailViewEditDraftKey(t *testing.T) {
	setKeybinds(t, func(_ *config.KeybindsConfig) {})
	v := helpEmailView(fetcher.Email{Body: "hello", Subject: "draft"})
	if msg := pressEmailKey(t, v, 'e'); msg != nil {
		if _, ok := msg.(EditServerDraftMsg); ok {
			t.Fatal("e opened a mail outside Drafts as a draft")
		}
	}
	v.SetDraft(true)
	if _, ok := pressEmailKey(t, v, 'e').(EditServerDraftMsg); !ok {
		t.Fatal("e on a draft did not ask to edit it")
	}
}
