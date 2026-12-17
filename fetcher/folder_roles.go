package fetcher

import (
	"slices"
	"sort"
	"strings"

	"github.com/emersion/go-imap/v2"
	"github.com/floatpane/matcha/config"
)

// Role folder names. Each account's special mailbox (Gmail's "[Gmail]/Sent
// Mail", Outlook's "Sent Items") is shown under one shared name, so the
// folder list merges them across accounts.
const (
	FolderDrafts  = "Drafts"
	FolderSent    = "Sent"
	FolderArchive = "Archive"
	FolderJunk    = "Junk"
	FolderTrash   = "Trash"
	FolderStarred = "Starred"
)

// RoleFolders lists the role folders in the order they are shown.
var RoleFolders = []string{FolderStarred, FolderDrafts, FolderSent, FolderArchive, FolderJunk, FolderTrash}

var roleAttrs = map[string]string{
	string(imap.MailboxAttrDrafts):  FolderDrafts,
	string(imap.MailboxAttrSent):    FolderSent,
	string(imap.MailboxAttrArchive): FolderArchive,
	string(imap.MailboxAttrJunk):    FolderJunk,
	string(imap.MailboxAttrTrash):   FolderTrash,
}

// roleNames finds the role of a mailbox on servers that send no special-use
// attribute for it (Outlook's Archive).
var roleNames = map[string]string{
	"drafts":           FolderDrafts,
	"sent":             FolderSent,
	"sent items":       FolderSent,
	"sent mail":        FolderSent,
	"sent messages":    FolderSent,
	"archive":          FolderArchive,
	"archives":         FolderArchive,
	"junk":             FolderJunk,
	"junk email":       FolderJunk,
	"junk e-mail":      FolderJunk,
	"spam":             FolderJunk,
	"trash":            FolderTrash,
	"bin":              FolderTrash,
	"deleted items":    FolderTrash,
	"deleted messages": FolderTrash,
}

// exchangeFolders are Exchange's calendar, contact and housekeeping stores,
// which Outlook lists over IMAP although they hold no mail worth reading.
var exchangeFolders = map[string]bool{
	"calendar":             true,
	"contacts":             true,
	"conversation history": true,
	"journal":              true,
	"notes":                true,
	"outbox":               true,
	"rss feeds":            true,
	"snoozed":              true,
	"sync issues":          true,
	"tasks":                true,
}

const gmailPrefix = "[Gmail]/"

// displayFolders gives each server mailbox the name it is shown under: role
// mailboxes take their role name, Gmail's "[Gmail]/" prefix is dropped, and
// Exchange's non-mail folders are left out. Mailbox keeps the server name.
func displayFolders(account *config.Account, folders []Folder) []Folder {
	role := make([]string, len(folders))
	taken := make(map[string]bool)
	assign := func(i int, r string) {
		if r != "" && !taken[r] && role[i] == "" {
			role[i] = r
			taken[r] = true
		}
	}
	for i, f := range folders {
		for _, a := range f.Attributes {
			assign(i, roleAttrs[a])
		}
	}
	for i, f := range folders {
		assign(i, roleNames[strings.ToLower(strings.TrimPrefix(f.Name, gmailPrefix))])
	}
	// Gmail has no archive mailbox: archiving removes the Inbox label and
	// leaves the mail in All Mail, which is where Matcha archives to.
	if account.ServiceProvider == config.ProviderGmail {
		for i, f := range folders {
			if hasAttr(f, imap.MailboxAttrAll) || f.Name == gmailPrefix+"All Mail" {
				assign(i, FolderArchive)
				if role[i] == FolderArchive {
					// All Mail's unread count repeats the Inbox's.
					folders[i].Unread = 0
				}
			}
		}
	}

	used := make(map[string]bool)
	for _, r := range role {
		used[r] = true
	}
	var out []Folder
	for i, f := range folders {
		if f.Name+"/" == gmailPrefix || hiddenFolder(account, f) {
			continue
		}
		f.Mailbox = f.Name
		switch {
		case role[i] != "":
			f.Name = role[i]
		case strings.HasPrefix(f.Name, gmailPrefix) && !used[strings.TrimPrefix(f.Name, gmailPrefix)]:
			f.Name = strings.TrimPrefix(f.Name, gmailPrefix)
		case used[f.Name] && !strings.EqualFold(f.Name, "INBOX"):
			// A plain folder whose name a role took keeps a distinct name.
			f.Name = f.Name + " (" + account.Email + ")"
		}
		out = append(out, f)
	}
	// Without a starred mailbox (Outlook), Starred is the Inbox's flagged
	// mail: same mailbox and UIDs, listed through a FLAGGED search.
	if !slices.ContainsFunc(out, func(f Folder) bool { return f.Name == FolderStarred }) &&
		slices.ContainsFunc(out, func(f Folder) bool { return f.Name == "INBOX" }) {
		out = append(out, Folder{Name: FolderStarred, Mailbox: "INBOX"})
	}
	return out
}

// flaggedView reports whether the shown folder lists only flagged mail of
// its mailbox (see displayFolders).
func flaggedView(account *config.Account, name string) bool {
	return name == FolderStarred && strings.EqualFold(serverMailbox(account, name), "INBOX")
}

// fetchFlaggedEmails lists the flagged mail of a mailbox, newest first.
func fetchFlaggedEmails(account *config.Account, mailbox string, limit uint32) ([]Email, error) {
	c, err := connect(account)
	if err != nil {
		return nil, err
	}
	// fetchEmailsByUID may replace c with a new connection: close the last one.
	defer func() { _ = c.Close() }()
	if _, err := c.Select(mailbox, &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		return nil, err
	}
	res, err := c.UIDSearch(&imap.SearchCriteria{Flag: []imap.Flag{imap.FlagFlagged}}, nil).Wait()
	if err != nil {
		return nil, err
	}
	var uids []uint32
	for _, uid := range res.AllUIDs() {
		uids = append(uids, uint32(uid))
	}
	emails, _, err := fetchEmailsByUID(&c, account, mailbox, uids)
	if err != nil {
		return nil, err
	}
	sort.Slice(emails, func(i, j int) bool { return emails[i].UID > emails[j].UID })
	return trimEmailsToLimit(emails, limit), nil
}

func hiddenFolder(account *config.Account, f Folder) bool {
	if account.ServiceProvider == config.ProviderGmail {
		// Gmail's guess at what matters, not a folder anyone files into.
		return hasAttr(f, imap.MailboxAttrImportant) || f.Name == gmailPrefix+"Important"
	}
	if account.ServiceProvider != "outlook" {
		return false
	}
	top := f.Name
	if f.Delimiter != "" {
		top, _, _ = strings.Cut(f.Name, f.Delimiter)
	}
	return exchangeFolders[strings.ToLower(top)]
}

func hasAttr(f Folder, attr imap.MailboxAttr) bool {
	for _, a := range f.Attributes {
		if strings.EqualFold(a, string(attr)) {
			return true
		}
	}
	return false
}

// serverMailbox turns a shown folder name into the account's server mailbox.
// Names that are not shown names (already server names) pass through.
// Graph accounts show their role folders under the role names and resolve
// them themselves; a folder cache from the account's IMAP days would map
// Starred to the whole INBOX.
func serverMailbox(account *config.Account, name string) string {
	if account == nil || account.Protocol == "graph" {
		return name
	}
	if cached, ok := config.GetCachedFolders(account.ID); ok {
		if m := cached.Mailboxes[name]; m != "" {
			return m
		}
	}
	return name
}
