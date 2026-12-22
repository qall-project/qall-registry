package client

import (
	"context"
	"crypto/tls"
	"errors"
	"time"

	"google.golang.org/grpc"

	"github.com/qall-project/qall-data/go/pkg/object"
)

const (
	DefaultTimeout        = 30 * time.Second
	DefaultMaxMessageSize = 64 * 1024 * 1024 // 64 MiB

	HeaderNamespace = "x-qall-namespace"
)

var (
	ErrBlockNotFound   = errors.New("block not found")
	ErrInvalidArgument = errors.New("invalid argument")
)

// BlockRegistryAuth holds credentials sent as gRPC metadata to block-registry-service.
// Priority order when multiple fields are set: custom HeaderName/HeaderValue, Token (Bearer), then Basic Auth.
type BlockRegistryAuth struct {
	Token       string
	Username    string
	Password    string
	HeaderName  string
	HeaderValue string
}

type Config struct {
	URL            string
	Namespace      string // Reserved for future namespace isolation (forwarded via x-qall-namespace metadata)
	Auth           *BlockRegistryAuth
	Insecure       bool        // Use plaintext gRPC (local / internal cluster)
	TLSConfig      *tls.Config // Optional custom TLS config when Insecure is false
	Timeout        time.Duration
	MaxMessageSize int
	Conn           *grpc.ClientConn // Optional pre-built connection (e.g. bufconn in tests)
}

type RegistryClient interface {
	Check(ctx context.Context, hashes []string) ([]string, error)
	Get(ctx context.Context, hashes []string) ([]object.Block, error)
	GetBlock(ctx context.Context, hash string) ([]byte, error)
	Push(ctx context.Context, blocks []object.Block) (int, error)
	Tag(ctx context.Context, tag object.Tag) (string, error)
	Resolve(ctx context.Context, name, version string) (string, error)
	ListTags(ctx context.Context, name string) ([]object.Tag, error)
	Untag(ctx context.Context, name, version string) (bool, error)
	Ping(ctx context.Context) error
	Close() error
}
