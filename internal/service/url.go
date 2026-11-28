package service

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/korzhev/yp-shorter/internal/model"
	"github.com/korzhev/yp-shorter/internal/repository"
)

// ErrEmptyURL and ErrEmptyID identify invalid input independently of transport.
var (
	ErrEmptyURL   = errors.New("empty URL")
	ErrEmptyID    = errors.New("empty ID")
	ErrDeletedURL = errors.New("URL has been deleted")
)

// AuditPub receives successful URL operations.
type AuditPub interface {
	Publish(action string, userID int, url string)
}

// URLService implements use cases shared by HTTP and gRPC facades.
type URLService struct {
	Links   IShortLinkService
	Audit   AuditPub
	BaseURL string
}

// IsDuplicateError recognizes duplicate original URLs in every storage backend.
func IsDuplicateError(err error) bool {
	if e, ok := errors.AsType[*pgconn.PgError](err); ok {
		return e.Code == "23505" && e.ConstraintName == "short_links_link_uidx"
	}
	if e, ok := errors.AsType[*repository.InMemoryDuplicateError](err); ok {
		return e.Link != ""
	}
	return false
}

// Shorten returns the link and whether it already existed; duplicates are reusable.
func (s URLService) Shorten(ctx context.Context, url string, userID int) (model.ShortLink, bool, error) {
	if url == "" {
		return model.ShortLink{}, false, ErrEmptyURL
	}
	link, err := s.Links.Save(ctx, url, userID)
	duplicate := IsDuplicateError(err)
	if duplicate {
		link, err = s.Links.GetByLink(ctx, url)
	}
	if err == nil && s.Audit != nil {
		s.Audit.Publish(model.AuditActionShorten, userID, url)
	}
	return link, duplicate, err
}

// Expand resolves an active link and publishes a follow event.
func (s URLService) Expand(ctx context.Context, id string, userID int) (model.ShortLink, error) {
	if id == "" {
		return model.ShortLink{}, ErrEmptyID
	}
	link, err := s.Links.GetByShort(ctx, id)
	if err != nil {
		return link, err
	}
	if link.Deleted {
		return link, ErrDeletedURL
	}
	if s.Audit != nil {
		s.Audit.Publish(model.AuditActionFollow, userID, link.Link)
	}
	return link, nil
}

// ShortURL formats the public HTTP URL, including when called through gRPC.
func (s URLService) ShortURL(id string) string { return strings.TrimRight(s.BaseURL, "/") + "/" + id }

// List returns only links owned by the authenticated user.
func (s URLService) List(ctx context.Context, userID int) ([]model.UserShortLinkResponse, error) {
	links, err := s.Links.GetByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}
	result := make([]model.UserShortLinkResponse, 0, len(links))
	for _, link := range links {
		result = append(result, model.UserShortLinkResponse{ShortURL: s.ShortURL(link.ID), OriginalURL: link.Link})
	}
	return result, nil
}
