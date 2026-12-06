package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/bwmarrin/snowflake"
	pb "github.com/korzhev/yp-shorter/api"
	"github.com/korzhev/yp-shorter/internal/config"
	"github.com/korzhev/yp-shorter/internal/handler"
	"github.com/korzhev/yp-shorter/internal/logger"
	"github.com/korzhev/yp-shorter/internal/middleware"
	"github.com/korzhev/yp-shorter/internal/service"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

const grpcShutdownTimeout = 5 * time.Second

func serveShortener(ctx context.Context, c config.Config, httpServer *http.Server, httpListener net.Listener, urls service.URLService, node *snowflake.Node) error {
	if c.GRPCAddr == "" {
		return serveUntilShutdown(ctx, httpServer, httpListener)
	}
	grpcListener, err := net.Listen("tcp", c.GRPCAddr)
	if err != nil {
		return fmt.Errorf("listen gRPC: %w", err)
	}
	defer func() { _ = grpcListener.Close() }()
	grpcServer, err := newGRPCServer(c, urls, node)
	if err != nil {
		return fmt.Errorf("initialize gRPC server: %w", err)
	}
	return serveBoth(ctx, httpServer, httpListener, grpcServer, grpcListener, grpcShutdownTimeout)
}

// newGRPCServer uses the same TLS, authentication and logging settings as HTTP.
func newGRPCServer(c config.Config, urls service.URLService, node *snowflake.Node) (*grpc.Server, error) {
	logRPC := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		start := time.Now()
		res, err := next(ctx, req)
		logger.Log.Infow("gRPC request", "method", info.FullMethod, "code", status.Code(err).String(), "duration", time.Since(start))
		return res, err
	}
	opts := []grpc.ServerOption{grpc.ChainUnaryInterceptor(logRPC, middleware.NewGRPCAuthInterceptor(c, node))}
	if c.EnableHTTPS {
		cert, err := tls.LoadX509KeyPair(c.TLSCertFile, c.TLSKeyFile)
		if err != nil {
			return nil, err
		}
		opts = append(opts, grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})))
	}
	server := grpc.NewServer(opts...)
	pb.RegisterShortenerServiceServer(server, &handler.GRPCHandler{URLs: urls})
	return server, nil
}

// serveBoth shuts down both transports on cancellation or failure of either listener.
func serveBoth(ctx context.Context, httpServer *http.Server, httpListener net.Listener, grpcServer *grpc.Server, grpcListener net.Listener, gracePeriod time.Duration) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	httpDone := make(chan error, 1)
	grpcDone := make(chan error, 1)
	go func() { httpDone <- serveUntilShutdown(ctx, httpServer, httpListener) }()
	go func() { grpcDone <- grpcServer.Serve(grpcListener) }()
	var httpErr, grpcErr error
	var httpStopped, grpcStopped bool
	select {
	case <-ctx.Done():
	case httpErr = <-httpDone:
		httpStopped = true
	case grpcErr = <-grpcDone:
		grpcStopped = true
	}
	cancel()
	grpcDrained := make(chan struct{})
	go func() {
		grpcServer.GracefulStop()
		close(grpcDrained)
	}()
	timer := time.NewTimer(gracePeriod)
	defer timer.Stop()
	var shutdownErr error
	select {
	case <-grpcDrained:
		if !grpcStopped {
			grpcErr = <-grpcDone
		}
	case <-timer.C:
		// Stop closes the transports, but may still contend with GracefulStop
		// while a handler is blocked. Let shutdown proceed independently.
		go grpcServer.Stop()
		shutdownErr = fmt.Errorf("gRPC graceful shutdown timed out after %s", gracePeriod)
	}
	if !httpStopped {
		httpErr = <-httpDone
	}
	if errors.Is(grpcErr, grpc.ErrServerStopped) {
		grpcErr = nil
	}
	return errors.Join(httpErr, grpcErr, shutdownErr)
}
