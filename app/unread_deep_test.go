package app

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/floatpane/matcha/config"
	"github.com/floatpane/matcha/fetcher"
	"github.com/floatpane/matcha/tui"
)

// The unread-only filter (U) filters the list in memory. It must still find
// an old unread email far down a large folder: the folder fetch hands the
// whole folder to the list (synced incrementally), so nothing is left on
// the server for the filter to miss.
func TestUnreadOnlyFindsOldUnreadDeepInLargeFolder(t *testing.T) {
	useFreshHome(t)
	useFetchRecorder(t)
	m := newFetchTestModel(t)
	m.config = &config.Config{Accounts: []config.Account{{ID: "a", FetchEmail: "a@example.com"}}}

	const n = 5000
	now := time.Now()
	emails := make([]fetcher.Email, n)
	for i := range emails {
		emails[i] = fetcher.Email{
			UID: uint32(n - i), AccountID: "a", IsRead: true,
			From: "someone@example.com", Subject: fmt.Sprintf("read mail %d", i),
			Date: now.Add(-time.Duration(i) * time.Hour),
		}
	}
	emails[n-1].IsRead = false
	emails[n-1].Subject = "the old unread one"

	m.Update(tui.FolderEmailsFetchedMsg{FolderName: "INBOX", Emails: emails})
	if view := ansi.Strip(m.View().Content); strings.Contains(view, "the old unread one") {
		t.Fatal("test setup: the old unread email is already on screen before U")
	}
	m.Update(tea.KeyPressMsg{Code: 'U', Text: "U"})
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "the old unread one") {
		t.Fatalf("U did not show the unread email %d mails down the folder:\n%s", n, view)
	}
}
