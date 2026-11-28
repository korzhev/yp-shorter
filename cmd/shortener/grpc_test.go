package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bwmarrin/snowflake"
	pb "github.com/korzhev/yp-shorter/api"
	"github.com/korzhev/yp-shorter/internal/config"
	"github.com/korzhev/yp-shorter/internal/logger"
	"github.com/korzhev/yp-shorter/internal/repository"
	"github.com/korzhev/yp-shorter/internal/service"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestGRPCServerTLSAndShutdown(t *testing.T) {
	require.NoError(t, logger.InitLogger("error"))
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(fixture.Close)
	cert := fixture.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	require.NoError(t, err)
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	require.NoError(t, os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0600))
	require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600))
	roots := x509.NewCertPool()
	roots.AddCert(fixture.Certificate())
	for _, secure := range []bool{false, true} {
		name := "plaintext"
		if secure {
			name = "TLS"
		}
		t.Run(name, func(t *testing.T) {
			c := config.Config{EnableHTTPS: secure, TLSCertFile: certPath, TLSKeyFile: keyPath, TokenSecret: "test", TokenExpMinutes: 5}
			node, err := snowflake.NewNode(1)
			require.NoError(t, err)
			db := repository.NewShortLinkDB("", "", config.InMemory)
			t.Cleanup(func() { _ = db.Close() })
			server, err := newGRPCServer(c, service.URLService{Links: service.ShortLinkService{ShortLinkDB: db}}, node)
			require.NoError(t, err)
			t.Cleanup(server.Stop)
			grpcListener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			httpListener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			httpServer := &http.Server{Handler: http.NotFoundHandler()}
			t.Cleanup(func() { _ = httpServer.Close() })
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- serveBoth(ctx, httpServer, httpListener, server, grpcListener) }()
			var creds credentials.TransportCredentials = insecure.NewCredentials()
			if secure {
				creds = credentials.NewTLS(&tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12})
			}
			conn, err := grpc.NewClient(grpcListener.Addr().String(), grpc.WithTransportCredentials(creds))
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			reqCtx, reqCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer reqCancel()
			_, err = pb.NewShortenerServiceClient(conn).ListUserURLs(reqCtx, &emptypb.Empty{})
			require.NoError(t, err)
			cancel()
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("servers did not stop")
			}
		})
	}
	_, err = newGRPCServer(config.Config{EnableHTTPS: true}, service.URLService{}, nil)
	require.Error(t, err)
}

func TestServeBothDrainsGRPC(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		close(started)
		<-release
		return &pb.UserURLsResponse{}, nil
	}))
	pb.RegisterShortenerServiceServer(server, &pb.UnimplementedShortenerServiceServer{})
	t.Cleanup(server.Stop)
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	gl, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	hl, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	hs := &http.Server{Handler: http.NotFoundHandler()}
	t.Cleanup(func() { _ = hs.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serveBoth(ctx, hs, hl, server, gl) }()
	conn, err := grpc.NewClient(gl.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	reqCtx, reqCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer reqCancel()
	result := make(chan error, 1)
	go func() {
		_, err := pb.NewShortenerServiceClient(conn).ListUserURLs(reqCtx, &emptypb.Empty{})
		result <- err
	}()
	select {
	case <-started:
	case <-reqCtx.Done():
		t.Fatal("RPC did not start")
	}
	cancel()
	select {
	case <-done:
		t.Fatal("shutdown did not wait for RPC")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	require.NoError(t, <-result)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-reqCtx.Done():
		t.Fatal("shutdown did not finish")
	}
}
