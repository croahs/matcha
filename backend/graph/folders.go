package graph

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/floatpane/matcha/backend"
	"github.com/floatpane/matcha/internal/graphapi"
)

// Shown folder names. They match the fetcher's role names, so the folder
// list merges a Graph account's Sent, Archive... with other accounts'.
const (
	folderInbox   = "INBOX"
	folderStarred = "Starred"
)

// roles maps Graph's well-known folder names to the names they are shown
// under. Exchange names folders in the mailbox language ("Sendte
// elementer"), so roles are found by well-known name, never by name.
var roles = []struct{ wellKnown, name, attr string }{
	{"inbox", folderInbox, ""},
	{"drafts", "Drafts", `\Drafts`},
	{"sentitems", "Sent", `\Sent`},
	{"archive", "Archive", `\Archive`},
	{"junkemail", "Junk", `\Junk`},
	{"deleteditems", "Trash", `\Trash`},
}

// hiddenWellKnown are Exchange folders that hold no mail worth reading.
// They and their subfolders are left out of the list.
var hiddenWellKnown = []string{"outbox", "conversationhistory", "syncissues", "scheduled", "clutter"}

type folderInfo struct {
	id   string
	name string // shown name
	path string // display-name path on the server
}

type folderState struct {
	wellKnown map[string]string // well-known name -> folder ID; absent when the mailbox has none
	folders   []folderInfo
}

// Folder state is per account and shared by providers: the fetcher makes a
// new provider for every call.
var (
	foldersMu    sync.Mutex
	foldersByAcc = map[string]*folderState{}
)

// wellKnownIDs finds the folder ID of every role and hidden folder with one
// $batch call, once per account and process. Folders a mailbox lacks (no
// Archive yet) answer 404 and are left out.
func (p *Provider) wellKnownIDs(ctx context.Context) (map[string]string, error) {
	foldersMu.Lock()
	cached := p.stateLocked().wellKnown
	foldersMu.Unlock()
	if cached != nil {
		return cached, nil
	}
	var reqs []graphapi.BatchRequest
	for _, r := range roles {
		reqs = append(reqs, graphapi.BatchRequest{ID: r.wellKnown, Method: http.MethodGet, URL: "/me/mailFolders/" + r.wellKnown + "?$select=id"})
	}
	for _, wk := range hiddenWellKnown {
		reqs = append(reqs, graphapi.BatchRequest{ID: wk, Method: http.MethodGet, URL: "/me/mailFolders/" + wk + "?$select=id"})
	}
	resps, err := p.api.Batch(ctx, reqs)
	if err != nil {
		return nil, err
	}
	ids := map[string]string{}
	for wk, r := range resps {
		if r.Status == http.StatusNotFound {
			continue
		}
		if err := r.Err(); err != nil {
			return nil, fmt.Errorf("graph: well-known folder %s: %w", wk, err)
		}
		var f struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(r.Body, &f); err != nil {
			return nil, err
		}
		ids[wk] = f.ID
	}
	foldersMu.Lock()
	p.stateLocked().wellKnown = ids
	foldersMu.Unlock()
	return ids, nil
}

func (p *Provider) stateLocked() *folderState {
	st, ok := foldersByAcc[p.account.ID]
	if !ok {
		st = &folderState{}
		foldersByAcc[p.account.ID] = st
	}
	return st
}

type mailFolder struct {
	ID               string `json:"id"`
	DisplayName      string `json:"displayName"`
	ChildFolderCount int    `json:"childFolderCount"`
	UnreadItemCount  uint32 `json:"unreadItemCount"`
}

const folderSelect = "?$top=100&$select=id,displayName,childFolderCount,unreadItemCount"

// FetchFolders lists the mailbox's folders, role folders under their role
// names (Inbox as "INBOX"), subfolders as "Parent/Child", Exchange's
// housekeeping folders left out, and Starred (flagged Inbox mail) added.
func (p *Provider) FetchFolders(ctx context.Context) ([]backend.Folder, error) {
	wk, err := p.wellKnownIDs(ctx)
	if err != nil {
		return nil, err
	}
	roleByID := map[string]int{}
	for i, r := range roles {
		if id := wk[r.wellKnown]; id != "" {
			roleByID[id] = i
		}
	}
	hidden := map[string]bool{}
	for _, h := range hiddenWellKnown {
		if id := wk[h]; id != "" {
			hidden[id] = true
		}
	}

	var infos []folderInfo
	var out []backend.Folder
	roleNames := map[string]bool{}
	for _, r := range roles {
		roleNames[r.name] = true
	}
	var walk func(target, shownParent, pathParent string) error
	walk = func(target, shownParent, pathParent string) error {
		var page []mailFolder
		_, err := p.api.EachPage(ctx, target, func(pg graphapi.Page) (bool, error) {
			var v []mailFolder
			if err := json.Unmarshal(pg.Value, &v); err != nil {
				return false, err
			}
			page = append(page, v...)
			return true, nil
		})
		if err != nil {
			return err
		}
		for _, f := range page {
			if hidden[f.ID] {
				continue
			}
			path := joinPath(pathParent, f.DisplayName)
			name := joinPath(shownParent, f.DisplayName)
			var attrs []string
			if i, ok := roleByID[f.ID]; ok {
				name = joinPath(shownParent, roles[i].name)
				if roles[i].attr != "" {
					attrs = []string{roles[i].attr}
				}
			} else if shownParent == "" && (roleNames[name] || strings.EqualFold(name, folderInbox) || name == folderStarred) {
				// A plain folder whose name a role took keeps a distinct name.
				name += " (" + p.account.Email + ")"
			}
			infos = append(infos, folderInfo{id: f.ID, name: name, path: path})
			out = append(out, backend.Folder{Name: name, Delimiter: "/", Attributes: attrs, Unread: f.UnreadItemCount})
			if f.ChildFolderCount > 0 {
				if err := walk("/me/mailFolders/"+url.PathEscape(f.ID)+"/childFolders"+folderSelect, name, path); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk("/me/mailFolders"+folderSelect, "", ""); err != nil {
		return nil, err
	}
	if wk["inbox"] != "" {
		out = append(out, backend.Folder{Name: folderStarred, Delimiter: "/"})
	}

	foldersMu.Lock()
	p.stateLocked().folders = infos
	foldersMu.Unlock()
	return out, nil
}

// folderPath is the URL of a folder reference from resolveFolder.
func folderPath(target string) string {
	return "/me/mailFolders/" + url.PathEscape(target)
}

func joinPath(parent, name string) string {
	if parent == "" {
		return name
	}
	return parent + "/" + name
}

// resolveFolder turns a folder argument into a Graph folder reference (a
// well-known name or a folder ID) and whether it is the Starred view.
// It takes shown names (from the fetcher and the daemon alike), server
// display-name paths (old IMAP-era folder caches) and folder IDs.
func (p *Provider) resolveFolder(ctx context.Context, folder string) (string, bool, error) {
	if folder == folderStarred {
		return "inbox", true, nil
	}
	for _, r := range roles {
		if folder == r.name || strings.EqualFold(folder, r.wellKnown) || (r.wellKnown == "inbox" && strings.EqualFold(folder, folderInbox)) {
			return r.wellKnown, false, nil
		}
	}
	if id := matchFolder(p.cachedFolders(), folder); id != "" {
		return id, false, nil
	}
	// Not listed yet, or the list is stale: list the folders once more.
	if _, err := p.FetchFolders(ctx); err != nil {
		return "", false, err
	}
	if id := matchFolder(p.cachedFolders(), folder); id != "" {
		return id, false, nil
	}
	return "", false, fmt.Errorf("graph: no folder %q", folder)
}

func (p *Provider) cachedFolders() []folderInfo {
	foldersMu.Lock()
	defer foldersMu.Unlock()
	return p.stateLocked().folders
}

func matchFolder(infos []folderInfo, folder string) string {
	for _, f := range infos {
		if f.name == folder {
			return f.id
		}
	}
	for _, f := range infos {
		if strings.EqualFold(f.path, folder) || f.id == folder {
			return f.id
		}
	}
	return ""
}
