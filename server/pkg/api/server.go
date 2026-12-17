package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	pb "github.com/qall-project/qall-registry/server/pkg/api/protobuf/registry_api_v1"
	v1 "github.com/qall-project/qall-registry/server/pkg/api/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

const defaultMaxMsgSize = 1024 * 1024 * 2000 // 2 GB

type Config struct {
	GRPCPort string
	HTTPPort string
}

func Run(ctx context.Context, service *v1.Service, cfg Config, logger *slog.Logger) error {
	grpcErrCh := make(chan error, 1)

	go func() {
		grpcErrCh <- runGRPC(ctx, service, cfg.GRPCPort, logger)
	}()

	var httpErrCh chan error
	if cfg.HTTPPort != "" {
		httpErrCh = make(chan error, 1)
		go func() {
			httpErrCh <- runHTTP(ctx, service, cfg.HTTPPort, logger)
		}()
	}

	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
		return nil
	case err := <-grpcErrCh:
		return fmt.Errorf("grpc server error: %w", err)
	case err := <-httpErrCh:
		return fmt.Errorf("http gateway error: %w", err)
	}
}

func runGRPC(ctx context.Context, service *v1.Service, port string, logger *slog.Logger) error {
	grpcServer := grpc.NewServer(
		grpc.MaxRecvMsgSize(defaultMaxMsgSize),
		grpc.MaxSendMsgSize(defaultMaxMsgSize),
	)
	pb.RegisterApiServer(grpcServer, service)

	listener, err := net.Listen("tcp", ":"+port)
	if err != nil {
		return fmt.Errorf("listen on :%s: %w", port, err)
	}

	go func() {
		<-ctx.Done()
		grpcServer.GracefulStop()
	}()

	logger.Info("starting block-registry gRPC server", slog.String("grpc_port", port))
	return grpcServer.Serve(listener)
}

func runHTTP(ctx context.Context, service *v1.Service, port string, logger *slog.Logger) error {
	mux := runtime.NewServeMux(
		runtime.WithMetadata(func(_ context.Context, req *http.Request) metadata.MD {
			return metadata.New(map[string]string{
				"grpcgateway-http-path": req.URL.Path,
			})
		}),
	)

	if err := pb.RegisterApiHandlerServer(ctx, mux, service); err != nil {
		return fmt.Errorf("register http gateway handler: %w", err)
	}

	srv := &http.Server{
		Addr:    "0.0.0.0:" + port,
		Handler: mux,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	logger.Info("starting block-registry HTTP gateway", slog.String("http_port", port))

	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}

	return nil
}
