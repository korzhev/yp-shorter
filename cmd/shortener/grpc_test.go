package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"flag"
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
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestLegacyHTTPOnPort9090(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"server_address":"localhost:9090"}`), 0600))
	t.Setenv("CONFIG", path)
	t.Setenv("SERVER_ADDRESS", "")
	t.Setenv("GRPC_SERVER_ADDRESS", "")
	t.Setenv("ENABLE_HTTPS", "")
	oldFlags, oldArgs, oldConfig := flag.CommandLine, os.Args, config.Conf
	t.Cleanup(func() { flag.CommandLine, os.Args, config.Conf = oldFlags, oldArgs, oldConfig })
	flag.CommandLine = flag.NewFlagSet("shortener", flag.ContinueOnError)
	os.Args = []string{"shortener"}
	require.NoError(t, config.ParseFlags())
	c := config.Conf
	require.Empty(t, c.GRPCAddr)

	listener, err := newServerListener(c)
	if err != nil {
		t.Skipf("cannot bind legacy HTTP address %s: %v", c.RunAddr, err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})}
	t.Cleanup(func() { _ = server.Close(); _ = listener.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serveShortener(ctx, c, server, listener, service.URLService{}, nil) }()
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://" + listener.Addr().String())
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusNoContent, response.StatusCode)
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP server did not stop")
	}
}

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
			go func() { done <- serveBoth(ctx, httpServer, httpListener, server, grpcListener, grpcShutdownTimeout) }()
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

func TestServeBothGRPCShutdown(t *testing.T) {
	t.Run("drains active RPC", func(t *testing.T) {
		testGRPCShutdown(t, grpcShutdownTimeout, false)
	})
	t.Run("stops stalled RPC after timeout", func(t *testing.T) {
		testGRPCShutdown(t, 100*time.Millisecond, true)
	})
}

func testGRPCShutdown(t *testing.T, gracePeriod time.Duration, forceStop bool) {
	t.Helper()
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
	go func() { done <- serveBoth(ctx, hs, hl, server, gl, gracePeriod) }()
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
	if forceStop {
		select {
		case err := <-done:
			require.ErrorContains(t, err, "gRPC graceful shutdown timed out")
		case <-reqCtx.Done():
			t.Fatal("shutdown waited for the blocked RPC")
		}
		select {
		case err := <-result:
			require.Equal(t, codes.Unavailable, status.Code(err))
		case <-reqCtx.Done():
			t.Fatal("forced shutdown did not interrupt the client RPC")
		}
		return
	}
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
