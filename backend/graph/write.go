package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/floatpane/matcha/backend"
	"github.com/floatpane/matcha/internal/graphapi"
	"github.com/floatpane/matcha/sender"
)

var errNoArchive = errors.New("graph: this mailbox has no Archive folder")

func (p *Provider) setRead(ctx context.Context, folder string, uid uint32, read bool) error {
	id, err := p.messageID(ctx, folder, uid)
	if err != nil {
		return err
	}
	return p.api.JSON(ctx, http.MethodPatch, messagePath(id), map[string]bool{"isRead": read}, nil)
}

// MarkAsRead marks messages read.
func (p *Provider) MarkAsRead(ctx context.Context, folder string, uids []uint32) error {
	return p.setReadAll(ctx, folder, uids, true)
}

// MarkAsUnread marks messages unread.
func (p *Provider) MarkAsUnread(ctx context.Context, folder string, uids []uint32) error {
	return p.setReadAll(ctx, folder, uids, false)
}

// setReadAll sets the read state of each message in turn, going on past a
// failure, and returns every error.
func (p *Provider) setReadAll(ctx context.Context, folder string, uids []uint32, read bool) error {
	var errs []error
	for _, uid := range uids {
		if err := p.setRead(ctx, folder, uid, read); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// DeleteEmail deletes a message. Like the IMAP expunge it replaces, it goes
// to Recoverable Items, not to Deleted Items.
func (p *Provider) DeleteEmail(ctx context.Context, folder string, uid uint32) error {
	return p.DeleteEmails(ctx, folder, []uint32{uid})
}

// ArchiveEmail moves a message to the well-known Archive folder.
func (p *Provider) ArchiveEmail(ctx context.Context, folder string, uid uint32) error {
	return p.ArchiveEmails(ctx, folder, []uint32{uid})
}

// MoveEmail moves a message to another folder.
func (p *Provider) MoveEmail(ctx context.Context, uid uint32, srcFolder, dstFolder string) error {
	return p.MoveEmails(ctx, []uint32{uid}, srcFolder, dstFolder)
}

// DeleteEmails deletes messages with $batch, 20 per request.
func (p *Provider) DeleteEmails(ctx context.Context, folder string, uids []uint32) error {
	return p.batch(ctx, folder, uids, func(id string) graphapi.BatchRequest {
		return graphapi.BatchRequest{Method: http.MethodDelete, URL: messagePath(id)}
	}, nil)
}

// ArchiveEmails moves messages to the Archive folder.
func (p *Provider) ArchiveEmails(ctx context.Context, folder string, uids []uint32) error {
	return p.batch(ctx, folder, uids, moveRequest("archive"), func(err error) error {
		if graphapi.IsNotFound(err) {
			return errNoArchive
		}
		return err
	})
}

// MoveEmails moves messages to dstFolder.
func (p *Provider) MoveEmails(ctx context.Context, uids []uint32, srcFolder, dstFolder string) error {
	target, starred, err := p.resolveFolder(ctx, dstFolder)
	if err != nil {
		return err
	}
	if starred {
		return fmt.Errorf("graph: cannot move mail to %s", folderStarred)
	}
	return p.batch(ctx, srcFolder, uids, moveRequest(target), nil)
}

func moveRequest(destination string) func(string) graphapi.BatchRequest {
	return func(id string) graphapi.BatchRequest {
		return graphapi.BatchRequest{
			Method: http.MethodPost,
			URL:    messagePath(id) + "/move",
			Body:   map[string]string{"destinationId": destination},
		}
	}
}

// batch sends one request per message through $batch and joins the errors
// of those that failed. mapErr, if set, rewrites a failed message's error.
func (p *Provider) batch(ctx context.Context, folder string, uids []uint32, build func(id string) graphapi.BatchRequest, mapErr func(error) error) error {
	var errs []error
	var reqs []graphapi.BatchRequest
	seen := map[uint32]bool{}
	for _, uid := range uids {
		if seen[uid] {
			continue
		}
		seen[uid] = true
		id, err := p.messageID(ctx, folder, uid)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		r := build(id)
		r.ID = strconv.FormatUint(uint64(uid), 10)
		reqs = append(reqs, r)
	}
	if len(reqs) == 0 {
		return errors.Join(errs...)
	}
	resps, err := p.api.Batch(ctx, reqs)
	if err != nil {
		return err
	}
	var moved []string
	for _, r := range reqs {
		resp, ok := resps[r.ID]
		if !ok {
			errs = append(errs, fmt.Errorf("graph: no answer for UID %s", r.ID))
			continue
		}
		if err := resp.Err(); err != nil {
			if mapErr != nil {
				err = mapErr(err)
			}
			errs = append(errs, err)
			continue
		}
		// A move answers with the message; record its ID in case it changed.
		var m struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(resp.Body, &m) == nil && m.ID != "" {
			moved = append(moved, m.ID)
		}
	}
	rememberIDs(p.account.ID, moved)
	return errors.Join(errs...)
}

// SendEmail builds and sends a message; sender delivers it through Graph
// for this account.
func (p *Provider) SendEmail(_ context.Context, msg *backend.OutgoingEmail) error {
	_, err := sender.SendEmail(
		p.account, msg.To, msg.Cc, msg.Bcc, msg.Subject, msg.PlainBody, msg.HTMLBody,
		msg.Images, msg.Attachments, msg.InReplyTo, msg.References,
		msg.SignSMIME, msg.EncryptSMIME, msg.SignPGP, msg.EncryptPGP,
	)
	return err
}
