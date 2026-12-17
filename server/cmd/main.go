package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/qall-project/qall-registry/server/pkg/api"
	v1 "github.com/qall-project/qall-registry/server/pkg/api/v1"
	bs "github.com/qall-project/qall-registry/server/pkg/blockstore"
	"github.com/qall-project/qall-registry/server/pkg/core"
	ds "github.com/qall-project/qall-registry/server/pkg/datastore"
)

type cliConfig struct {
	dir         string
	grpcPort    string
	httpPort    string
	blockstore  string
	datastore   string
	postgresDSN string

	s3Endpoint  string
	s3Region    string
	s3AccessKey string
	s3SecretKey string
	s3Bucket    string
}

func parseFlags() cliConfig {
	var cfg cliConfig
	flag.StringVar(&cfg.dir, "directory", ".registry-data", "base folder path relative to working directory")
	flag.StringVar(&cfg.grpcPort, "grpc-port", "50051", "gRPC server port")
	flag.StringVar(&cfg.httpPort, "http-port", "50052", "HTTP gateway port (empty to disable)")
	flag.StringVar(&cfg.blockstore, "blockstore", "local", "block store backend: local or s3")
	flag.StringVar(&cfg.datastore, "datastore", "local", "data store backend: local or pgsql")
	flag.StringVar(&cfg.postgresDSN, "postgres-dsn", os.Getenv("POSTGRES_DSN"), "PostgreSQL DSN (fallback: POSTGRES_DSN)")

	flag.StringVar(&cfg.s3Endpoint, "s3-endpoint", "", "S3 endpoint with scheme (e.g. http://s3:9000)")
	flag.StringVar(&cfg.s3Region, "s3-region", "fr-par", "S3 region")
	flag.StringVar(&cfg.s3AccessKey, "s3-access-key", os.Getenv("S3_ACCESS_KEY"), "S3 access key (fallback: S3_ACCESS_KEY)")
	flag.StringVar(&cfg.s3SecretKey, "s3-secret-key", os.Getenv("S3_SECRET_KEY"), "S3 secret key (fallback: S3_SECRET_KEY)")
	flag.StringVar(&cfg.s3Bucket, "s3-bucket", "", "S3 bucket name")
	flag.Parse()
	return cfg
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg := parseFlags()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, cfg, logger); err != nil {
		logger.Error("qall-registry exited with error", slog.Any("error", err))
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg cliConfig, logger *slog.Logger) error {
	workingDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}

	var dataRoot string
	if cfg.blockstore == "local" || cfg.datastore == "local" {
		dataRoot = filepath.Join(workingDir, cfg.dir)
		if err := os.MkdirAll(dataRoot, 0o755); err != nil {
			return fmt.Errorf("create data root %s: %w", dataRoot, err)
		}
		logger.Info("using local data root", slog.String("path", dataRoot))
	}

	var bStore bs.BlockStore
	switch cfg.blockstore {
	case "local":
		bStore, err = bs.NewLocalBlockStore(dataRoot)
		if err != nil {
			return fmt.Errorf("init local blockstore: %w", err)
		}
	case "s3":
		bStore, err = bs.NewS3BlockStore(bs.S3Config{
			Endpoint:  cfg.s3Endpoint,
			Region:    cfg.s3Region,
			AccessKey: cfg.s3AccessKey,
			SecretKey: cfg.s3SecretKey,
			Bucket:    cfg.s3Bucket,
		})
		if err != nil {
			return fmt.Errorf("init s3 blockstore: %w", err)
		}
	default:
		return fmt.Errorf("unknown block store backend: %s", cfg.blockstore)
	}

	var dStore ds.DataStore
	switch cfg.datastore {
	case "local":
		dStore, err = ds.NewLocalDataStore(dataRoot)
		if err != nil {
			return fmt.Errorf("init local datastore: %w", err)
		}
	case "pgsql":
		pgStore, err := ds.NewPostgresDataStore(ctx, ds.PostgresConfig{
			DSN:             cfg.postgresDSN,
			MaxConns:        10,
			MinConns:        2,
			MaxConnLifetime: 30 * time.Minute,
		})
		if err != nil {
			return fmt.Errorf("init postgres datastore: %w", err)
		}
		defer pgStore.Close()

		if err := pgStore.Migrate(ctx); err != nil {
			return fmt.Errorf("migrate postgres schema: %w", err)
		}
		dStore = pgStore
	default:
		return fmt.Errorf("unknown data store backend: %s", cfg.datastore)
	}

	registryCore := core.NewRegistryCore(bStore, dStore)
	service := v1.NewService(registryCore)

	return api.Run(ctx, service, api.Config{
		GRPCPort: cfg.grpcPort,
		HTTPPort: cfg.httpPort,
	}, logger)
}
