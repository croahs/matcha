package fetcher

import (
	"testing"

	"github.com/floatpane/matcha/config"
)

func shown(folders []Folder) map[string]string {
	m := make(map[string]string)
	for _, f := range folders {
		m[f.Name] = f.Mailbox
	}
	return m
}

func TestDisplayFoldersGmail(t *testing.T) {
	acc := &config.Account{ServiceProvider: config.ProviderGmail}
	got := shown(displayFolders(acc, []Folder{
		{Name: "INBOX"},
		{Name: "[Gmail]", Attributes: []string{`\NonExistent`}},
		{Name: "[Gmail]/All Mail", Attributes: []string{`\All`}},
		{Name: "[Gmail]/Bin", Attributes: []string{`\Trash`}},
		{Name: "[Gmail]/Drafts", Attributes: []string{`\Drafts`}},
		{Name: "[Gmail]/Sent Mail", Attributes: []string{`\Sent`}},
		{Name: "[Gmail]/Spam", Attributes: []string{`\Junk`}},
		{Name: "[Gmail]/Starred", Attributes: []string{`\Flagged`}},
		{Name: "[Gmail]/Important", Attributes: []string{`\Important`}},
	}))
	want := map[string]string{
		"INBOX": "INBOX", "Archive": "[Gmail]/All Mail", "Trash": "[Gmail]/Bin",
		"Drafts": "[Gmail]/Drafts", "Sent": "[Gmail]/Sent Mail", "Junk": "[Gmail]/Spam",
		"Starred": "[Gmail]/Starred",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s -> %q, want %q", k, got[k], v)
		}
	}
}

func TestDisplayFoldersOutlook(t *testing.T) {
	acc := &config.Account{ServiceProvider: "outlook"}
	got := shown(displayFolders(acc, []Folder{
		{Name: "Archive"},
		{Name: "Calendar", Delimiter: "/"},
		{Name: "Calendar/Birthdays", Delimiter: "/"},
		{Name: "Deleted Items", Attributes: []string{`\Trash`}},
		{Name: "INBOX"},
		{Name: "Junk Email", Attributes: []string{`\Junk`}},
		{Name: "Sent Items", Attributes: []string{`\Sent`}},
		{Name: "Sync Issues/Conflicts", Delimiter: "/"},
		{Name: "Projects", Delimiter: "/"},
	}))
	want := map[string]string{
		"Archive": "Archive", "Trash": "Deleted Items", "INBOX": "INBOX",
		"Junk": "Junk Email", "Sent": "Sent Items", "Projects": "Projects",
		"Starred": "INBOX",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s -> %q, want %q", k, got[k], v)
		}
	}
}
