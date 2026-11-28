package middleware

import (
	"context"
	"strings"
	"time"

	"github.com/bwmarrin/snowflake"
	"github.com/korzhev/yp-shorter/internal/config"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// NewGRPCAuthInterceptor shares HTTP JWT identities using authorization metadata.
// Missing credentials create a user and return a token in response headers.
func NewGRPCAuthInterceptor(c config.Config, node *snowflake.Node) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		values := md.Get("authorization")
		var id int
		if len(values) == 0 {
			id = int(node.Generate().Int64())
			token, err := BuildJWTString(time.Duration(c.TokenExpMinutes)*time.Minute, id, c.TokenSecret)
			if err != nil {
				return nil, status.Error(codes.Internal, "cannot create token")
			}
			if err := grpc.SetHeader(ctx, metadata.Pairs("authorization", "Bearer "+token)); err != nil {
				return nil, status.Error(codes.Internal, "cannot send token")
			}
		} else {
			if len(values) != 1 {
				return nil, status.Error(codes.Unauthenticated, "expected one authorization value")
			}
			parts := strings.Fields(values[0])
			var token string
			switch {
			case len(parts) == 1:
				token = parts[0]
			case len(parts) == 2 && strings.EqualFold(parts[0], "Bearer"):
				token = parts[1]
			default:
				return nil, status.Error(codes.Unauthenticated, "invalid authorization")
			}
			id = GetUserID(token, c.TokenSecret)
			if id == 0 {
				return nil, status.Error(codes.Unauthenticated, "invalid token")
			}
		}
		return next(context.WithValue(ctx, UserIDContextKey, id), req)
	}
}
