package handler

import (
	"context"
	"database/sql"
	"errors"

	pb "github.com/korzhev/yp-shorter/api"
	"github.com/korzhev/yp-shorter/internal/middleware"
	"github.com/korzhev/yp-shorter/internal/repository"
	"github.com/korzhev/yp-shorter/internal/service"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

// GRPCHandler is the protobuf facade for the shared URL use cases.
type GRPCHandler struct {
	pb.UnimplementedShortenerServiceServer
	URLs service.URLService
}

func grpcUser(ctx context.Context) (int, error) {
	id, ok := ctx.Value(middleware.UserIDContextKey).(int)
	if !ok || id == 0 {
		return 0, status.Error(codes.Unauthenticated, "missing user")
	}
	return id, nil
}

func grpcError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return status.FromContextError(err).Err()
	case errors.Is(err, service.ErrEmptyURL), errors.Is(err, service.ErrEmptyID):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, service.ErrDeletedURL):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, repository.ErrNotFound):
		return status.Error(codes.NotFound, "URL not found")
	default:
		return status.Error(codes.Internal, "URL operation failed")
	}
}

// ShortenURL reuses an existing short URL when the original URL is duplicated.
func (h *GRPCHandler) ShortenURL(ctx context.Context, req *pb.URLShortenRequest) (*pb.URLShortenResponse, error) {
	id, err := grpcUser(ctx)
	if err != nil {
		return nil, err
	}
	link, _, err := h.URLs.Shorten(ctx, req.GetUrl(), id)
	if err != nil {
		return nil, grpcError(err)
	}
	return &pb.URLShortenResponse{Result: h.URLs.ShortURL(link.ID)}, nil
}

// ExpandURL returns the original URL without an HTTP redirect.
func (h *GRPCHandler) ExpandURL(ctx context.Context, req *pb.URLExpandRequest) (*pb.URLExpandResponse, error) {
	id, err := grpcUser(ctx)
	if err != nil {
		return nil, err
	}
	link, err := h.URLs.Expand(ctx, req.GetId(), id)
	if err != nil {
		return nil, grpcError(err)
	}
	return &pb.URLExpandResponse{Result: link.Link}, nil
}

// ListUserURLs returns an empty collection when the user has no links.
func (h *GRPCHandler) ListUserURLs(ctx context.Context, _ *emptypb.Empty) (*pb.UserURLsResponse, error) {
	id, err := grpcUser(ctx)
	if err != nil {
		return nil, err
	}
	links, err := h.URLs.List(ctx, id)
	if err != nil {
		return nil, grpcError(err)
	}
	res := &pb.UserURLsResponse{Url: make([]*pb.URLData, 0, len(links))}
	for _, link := range links {
		res.Url = append(res.Url, &pb.URLData{ShortUrl: link.ShortURL, OriginalUrl: link.OriginalURL})
	}
	return res, nil
}
