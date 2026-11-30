package app

import (
	"log"
	"net/url"
	"os/exec"
	"runtime"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/floatpane/matcha/tui"
)

// openLink opens a link chosen in an email: mailto links start a new message
// in Matcha, anything else goes to the system's default browser.
func (m *Model) openLink(raw string) tea.Cmd {
	u, err := url.Parse(raw)
	if err != nil {
		return m.showErrorCmd("Invalid link: " + raw)
	}
	if strings.EqualFold(u.Scheme, "mailto") {
		to, subject, body := parseMailto(u)
		return func() tea.Msg { return tui.GoToSendMsg{To: to, Subject: subject, Body: body} }
	}

	var cmd *exec.Cmd
	switch runtime.GOOS {
	case goosDarwin:
		cmd = exec.Command("open", raw) //nolint:noctx
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", raw) //nolint:noctx
	default:
		cmd = exec.Command("xdg-open", raw) //nolint:noctx
	}
	if err := cmd.Start(); err != nil {
		return m.showErrorCmd("Could not open link: " + err.Error())
	}
	// Reap the launcher so it does not linger as a zombie.
	go func() {
		if err := cmd.Wait(); err != nil {
			log.Printf("opening %s: %v", raw, err)
		}
	}()
	return m.showInfoCmd("Opened " + strings.TrimPrefix(u.Hostname(), "www."))
}
