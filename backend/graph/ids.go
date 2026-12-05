package graph

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/floatpane/matcha/config"
)

// The app addresses mail by uint32 UID; Graph by string ID. A UID is the
// FNV-32a hash of the immutable ID (as for JMAP), and the reverse map is
// kept per account in memory and on disk: the TUI lists mail and the daemon
// deletes, archives and moves it, so the daemon must find IDs the TUI saw.
// A UID two IDs hash to is stored as "" and never acted on.

func idToUID(id string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(id)) //nolint:gosec
	if v := h.Sum32(); v != 0 {
		return v
	}
	return 1
}

type accountIDs struct {
	ids     map[uint32]string
	modTime time.Time // of the file when last read
}

var (
	idsMu     sync.Mutex
	idsByAcct = map[string]*accountIDs{}
)

// errAmbiguousUID is returned for a UID two messages share.
func errAmbiguousUID(uid uint32) error {
	return fmt.Errorf("graph: UID %d matches more than one message; not acting on it", uid)
}

func idsPath(accountID string) (string, error) {
	dir, err := config.GetCacheDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(accountID))
	return filepath.Join(dir, "graph_ids", hex.EncodeToString(sum[:8])+".json"), nil
}

// merge adds id under uid, marking the UID ambiguous when another ID holds
// it. It reports whether the map changed.
func merge(ids map[uint32]string, uid uint32, id string) bool {
	cur, ok := ids[uid]
	switch {
	case !ok:
		ids[uid] = id
		return true
	case cur != id && cur != "":
		ids[uid] = ""
		return true
	}
	return false
}

func readIDsFile(path string) (map[uint32]string, time.Time, error) {
	out := map[uint32]string{}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return out, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	data, err := config.SecureReadFile(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	var raw map[string]string
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, time.Time{}, fmt.Errorf("%s: %w", path, err)
	}
	for k, v := range raw {
		if uid, err := strconv.ParseUint(k, 10, 32); err == nil {
			out[uint32(uid)] = v
		}
	}
	return out, info.ModTime(), nil
}

// account returns the account's map, reading the file when it changed
// since the last read. idsMu must be held.
func account(accountID string) *accountIDs {
	a, ok := idsByAcct[accountID]
	if !ok {
		a = &accountIDs{ids: map[uint32]string{}}
		idsByAcct[accountID] = a
	}
	path, err := idsPath(accountID)
	if err != nil {
		return a
	}
	info, err := os.Stat(path)
	if err != nil || info.ModTime().Equal(a.modTime) {
		return a
	}
	disk, mod, err := readIDsFile(path)
	if err != nil {
		log.Printf("graph: could not read message IDs: %v", err)
		return a
	}
	for uid, id := range disk {
		if id == "" {
			a.ids[uid] = ""
		} else {
			merge(a.ids, uid, id)
		}
	}
	a.modTime = mod
	return a
}

// rememberIDs records the IDs of listed messages and writes new ones to
// the account's file.
func rememberIDs(accountID string, ids []string) {
	if len(ids) == 0 {
		return
	}
	idsMu.Lock()
	defer idsMu.Unlock()
	a := account(accountID)
	added := map[uint32]string{}
	for _, id := range ids {
		uid := idToUID(id)
		if merge(a.ids, uid, id) {
			added[uid] = a.ids[uid]
		}
	}
	if len(added) == 0 {
		return
	}
	if err := saveIDs(accountID, a, added); err != nil {
		log.Printf("graph: could not save message IDs: %v", err)
	}
}

// saveIDs merges added into the file under a cross-process lock.
func saveIDs(accountID string, a *accountIDs, added map[uint32]string) error {
	path, err := idsPath(accountID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	unlock, err := lockAcrossProcesses(path)
	if err != nil {
		return err
	}
	defer unlock()

	// A map that cannot be read is never replaced: it holds the other
	// process's IDs and the marks that keep colliding UIDs from being acted on.
	disk, _, err := readIDsFile(path)
	if err != nil {
		return err
	}
	for uid, id := range added {
		if id == "" {
			disk[uid] = ""
		} else {
			merge(disk, uid, id)
		}
		a.ids[uid] = disk[uid]
	}
	raw := make(map[string]string, len(disk))
	for uid, id := range disk {
		raw[strconv.FormatUint(uint64(uid), 10)] = id
		if _, ok := a.ids[uid]; !ok || id == "" {
			a.ids[uid] = id
		}
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	if err := config.SecureWriteFile(path, data, 0o600); err != nil {
		return err
	}
	if info, err := os.Stat(path); err == nil {
		a.modTime = info.ModTime()
	}
	return nil
}

// lookupID returns the message ID for uid, "" when it is not known.
func lookupID(accountID string, uid uint32) (string, error) {
	idsMu.Lock()
	defer idsMu.Unlock()
	id, ok := account(accountID).ids[uid]
	if ok && id == "" {
		return "", errAmbiguousUID(uid)
	}
	return id, nil
}
