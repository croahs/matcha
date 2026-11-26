package graph

import (
	"context"

	"github.com/floatpane/matcha/backend"
)

func (p *Provider) MarkAsRead(context.Context, string, uint32) error { return backend.ErrNotSupported }
func (p *Provider) MarkAsUnread(context.Context, string, uint32) error {
	return backend.ErrNotSupported
}
func (p *Provider) DeleteEmail(context.Context, string, uint32) error { return backend.ErrNotSupported }
func (p *Provider) ArchiveEmail(context.Context, string, uint32) error {
	return backend.ErrNotSupported
}
func (p *Provider) MoveEmail(context.Context, uint32, string, string) error {
	return backend.ErrNotSupported
}
func (p *Provider) DeleteEmails(context.Context, string, []uint32) error {
	return backend.ErrNotSupported
}
func (p *Provider) ArchiveEmails(context.Context, string, []uint32) error {
	return backend.ErrNotSupported
}
func (p *Provider) MoveEmails(context.Context, []uint32, string, string) error {
	return backend.ErrNotSupported
}
func (p *Provider) Search(context.Context, string, backend.SearchQuery) ([]backend.Email, error) {
	return nil, backend.ErrNotSupported
}
func (p *Provider) SendEmail(context.Context, *backend.OutgoingEmail) error {
	return backend.ErrNotSupported
}
