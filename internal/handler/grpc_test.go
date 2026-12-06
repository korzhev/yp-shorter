package handler

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/snowflake"
	pb "github.com/korzhev/yp-shorter/api"
	"github.com/korzhev/yp-shorter/internal/config"
	"github.com/korzhev/yp-shorter/internal/logger"
	"github.com/korzhev/yp-shorter/internal/middleware"
	"github.com/korzhev/yp-shorter/internal/model"
	"github.com/korzhev/yp-shorter/internal/repository"
	"github.com/korzhev/yp-shorter/internal/service"
	"github.com/korzhev/yp-shorter/mocks"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestGRPCRoundTrip(t *testing.T) {
	require.NoError(t, logger.InitLogger("error"))
	db := repository.NewShortLinkDB("", "", config.InMemory)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	node, err := snowflake.NewNode(1)
	require.NoError(t, err)
	c := config.Config{TokenSecret: "grpc-test", TokenExpMinutes: 5}
	server := grpc.NewServer(grpc.UnaryInterceptor(middleware.NewGRPCAuthInterceptor(c, node)))
	pb.RegisterShortenerServiceServer(server, &GRPCHandler{URLs: service.URLService{
		Links: service.ShortLinkService{ShortLinkDB: db, Charset: config.DefaultCharset, IDLength: 6}, BaseURL: "http://short.test",
	}})
	listener := bufconn.Listen(1024 * 1024)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() { server.Stop(); require.NoError(t, <-done); _ = listener.Close() })
	conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	client := pb.NewShortenerServiceClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var headers metadata.MD
	created, err := client.ShortenURL(ctx, &pb.URLShortenRequest{Url: "https://example.com"}, grpc.Header(&headers))
	require.NoError(t, err)
	require.Len(t, headers.Get("authorization"), 1)
	auth := headers.Get("authorization")[0]
	userCtx := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", auth))
	duplicate, err := client.ShortenURL(userCtx, &pb.URLShortenRequest{Url: "https://example.com"})
	require.NoError(t, err)
	require.Equal(t, created.Result, duplicate.Result)
	id := strings.TrimPrefix(created.Result, "http://short.test/")
	expanded, err := client.ExpandURL(userCtx, &pb.URLExpandRequest{Id: id})
	require.NoError(t, err)
	require.Equal(t, "https://example.com", expanded.Result)
	list, err := client.ListUserURLs(userCtx, &emptypb.Empty{})
	require.NoError(t, err)
	require.Len(t, list.Url, 1)
	// The same identity and storage are visible through the HTTP facade.
	oldConfig := config.Conf
	config.Conf.BaseResultAddr = "http://short.test"
	t.Cleanup(func() { config.Conf = oldConfig })
	httpHandler := ShortLinkHandler{ShortLinkService: service.ShortLinkService{ShortLinkDB: db}}
	router := middleware.NewAuthMiddleware(c, node)(http.HandlerFunc(httpHandler.APIGetLinksByUserIDHandlerFunc))
	request := httptest.NewRequest(http.MethodGet, "/api/user/urls", nil)
	request.AddCookie(&http.Cookie{Name: "Auth", Value: strings.TrimPrefix(auth, "Bearer ")})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code)
	require.Contains(t, response.Body.String(), created.Result)
	require.Equal(t, created.Result, list.Url[0].ShortUrl)
	require.Equal(t, expanded.Result, list.Url[0].OriginalUrl)
	list, err = client.ListUserURLs(ctx, &emptypb.Empty{})
	require.NoError(t, err)
	require.Empty(t, list.Url, "a new user must not see another user's links")
	_, err = client.ShortenURL(userCtx, &pb.URLShortenRequest{})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	_, err = client.ExpandURL(userCtx, &pb.URLExpandRequest{})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	_, err = client.ExpandURL(userCtx, &pb.URLExpandRequest{Id: "missing"})
	require.Equal(t, codes.NotFound, status.Code(err))
	expired, err := middleware.BuildJWTString(-time.Minute, 42, c.TokenSecret)
	require.NoError(t, err)
	wrongSecret, err := middleware.BuildJWTString(time.Minute, 42, "wrong")
	require.NoError(t, err)
	for _, values := range [][]string{{"invalid"}, {""}, {"Basic token"}, {expired}, {wrongSecret}, {auth, auth}} {
		badCtx := metadata.NewOutgoingContext(ctx, metadata.MD{"authorization": values})
		_, err = client.ListUserURLs(badCtx, &emptypb.Empty{})
		require.Equal(t, codes.Unauthenticated, status.Code(err))
	}
	// An HTTP Auth cookie contains the same JWT without the Bearer prefix.
	rawCtx := metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", strings.TrimPrefix(auth, "Bearer ")))
	list, err = client.ListUserURLs(rawCtx, &emptypb.Empty{})
	require.NoError(t, err)
	require.Len(t, list.Url, 1)
}

func TestGRPCExpandErrors(t *testing.T) {
	for _, tt := range []struct {
		name string
		link model.ShortLink
		err  error
		code codes.Code
	}{
		{"deleted", model.ShortLink{Deleted: true}, nil, codes.FailedPrecondition},
		{"missing SQL", model.ShortLink{}, sql.ErrNoRows, codes.NotFound},
		{"storage failure", model.ShortLink{}, errors.New("private database details"), codes.Internal},
		{"canceled", model.ShortLink{}, context.Canceled, codes.Canceled},
		{"deadline", model.ShortLink{}, context.DeadlineExceeded, codes.DeadlineExceeded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			links := mocks.NewMockIShortLinkService(gomock.NewController(t))
			links.EXPECT().GetByShort(gomock.Any(), "id").Return(tt.link, tt.err)
			h := &GRPCHandler{URLs: service.URLService{Links: links}}
			ctx := context.WithValue(context.Background(), middleware.UserIDContextKey, 42)
			_, err := h.ExpandURL(ctx, &pb.URLExpandRequest{Id: "id"})
			require.Equal(t, tt.code, status.Code(err))
			require.NotContains(t, err.Error(), "private database details")
		})
	}
}
