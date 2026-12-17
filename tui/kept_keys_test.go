package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/fetcher"
	"github.com/floatpane/matcha/view"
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
	v.SetFolder("Drafts")
	if msg, ok := pressEmailKey(t, v, 'e').(EditServerDraftMsg); !ok || msg.Folder != "Drafts" {
		t.Fatalf("e on a draft gave %#v, want EditServerDraftMsg from Drafts", msg)
	}
}

// hasHint reports whether hints holds one with this description.
func hasHint(hints []keyHint, desc string) bool {
	for _, h := range hints {
		if h.Desc == desc {
			return true
		}
	}
	return false
}

// p steps to the previous email, so the footer offers no patch on p; a
// patch key of its own is offered.
func TestEmailViewPatchHintOnlyOnReachableKey(t *testing.T) {
	setKeybinds(t, func(_ *config.KeybindsConfig) {})
	v := helpEmailView(fetcher.Email{Body: "hello"})
	v.isPatch, v.patchInfo = true, &view.PatchInfo{HasDiff: true}
	if hasHint(v.hintsFor(false), "apply patch") {
		t.Fatal("footer offers apply patch on p, which steps to the previous email")
	}
	setKeybinds(t, func(kb *config.KeybindsConfig) { kb.Email.ApplyPatch = "A" })
	if !hasHint(v.hintsFor(false), "apply patch") {
		t.Fatal("footer hides apply patch on its own key")
	}
}

// The email pane of a split reply opens links, and its footer says so.
func TestReplyPaneShowsOpenLinkHint(t *testing.T) {
	setKeybinds(t, func(_ *config.KeybindsConfig) {})
	v := helpEmailView(fetcher.Email{Body: "hello"})
	v.readOnly = true
	if hasHint(v.hintsFor(false), "open link") {
		t.Fatal("open link offered on an email without links")
	}
	v.links = []view.Link{{URL: "https://example.com"}}
	if !hasHint(v.hintsFor(false), "open link") {
		t.Fatal("reply pane hides open link on an email with links")
	}
}
