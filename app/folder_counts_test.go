package app

import (
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/floatpane/matcha/tui"
)

// A read or unread change schedules a refetch of the sidebar's unread
// counts, so they follow it. The refresh is a one-second debounce tick, longer
// than runBatch waits, so the commands are run here to completion.
func TestReadChangeRefreshesSidebarCounts(t *testing.T) {
	useFreshHome(t)
	m := newFetchTestModel(t)
	for _, msg := range []any{tui.EmailMarkedReadMsg{}, tui.EmailMarkedUnreadMsg{}} {
		_, cmd := m.Update(msg)
		found := false
		for _, out := range runAll(cmd) {
			if _, ok := out.(folderCountsSyncMsg); ok {
				found = true
			}
		}
		if !found {
			t.Fatalf("%T did not schedule a sidebar count refresh", msg)
		}
	}
}

// runAll runs cmd and any batch or sequence inside it to completion, without
// runBatch's timeout.
func runAll(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if cmds, ok := nestedCmds(msg); ok {
		var msgs []tea.Msg
		for _, c := range cmds {
			msgs = append(msgs, runAll(c)...)
		}
		return msgs
	}
	if msg == nil {
		return nil
	}
	return []tea.Msg{msg}
}
