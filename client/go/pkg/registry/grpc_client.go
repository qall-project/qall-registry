package registry

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"github.com/qall-project/qall-data/go/pkg/object"
	pb "github.com/qall-project/qall-registry/server/pkg/api/protobuf/registry_api_v1"
)

var _ RegistryClient = (*GrpcRegistryClient)(nil)

type GrpcRegistryClient struct {
	target    string
	namespace string
	auth      *BlockRegistryAuth
	timeout   time.Duration
	conn      *grpc.ClientConn
	ownsConn  bool
	stub      pb.ApiClient
}

func NewGrpcRegistryClient(cfg Config) (*GrpcRegistryClient, error) {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}

	maxMsgSize := cfg.MaxMessageSize
	if maxMsgSize <= 0 {
		maxMsgSize = DefaultMaxMessageSize
	}

	var authCopy *BlockRegistryAuth
	if cfg.Auth != nil {
		cp := *cfg.Auth
		authCopy = &cp
	}

	if cfg.Conn != nil {
		return &GrpcRegistryClient{
			target:    cfg.Conn.Target(),
			namespace: strings.TrimSpace(cfg.Namespace),
			auth:      authCopy,
			timeout:   timeout,
			conn:      cfg.Conn,
			ownsConn:  false,
			stub:      pb.NewApiClient(cfg.Conn),
		}, nil
	}

	target := normalizeTarget(cfg.URL)
	if target == "" {
		return nil, fmt.Errorf("%w: registry URL is required", ErrInvalidArgument)
	}

	var transportCreds credentials.TransportCredentials
	if cfg.Insecure {
		transportCreds = insecure.NewCredentials()
	} else {
		transportCreds = credentials.NewTLS(cfg.TLSConfig)
	}

	conn, err := grpc.NewClient(
		target,
		grpc.WithTransportCredentials(transportCreds),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(maxMsgSize),
			grpc.MaxCallSendMsgSize(maxMsgSize),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("create registry grpc client (%s): %w", target, err)
	}

	return &GrpcRegistryClient{
		target:    target,
		namespace: strings.TrimSpace(cfg.Namespace),
		auth:      authCopy,
		timeout:   timeout,
		conn:      conn,
		ownsConn:  true,
		stub:      pb.NewApiClient(conn),
	}, nil
}

func (c *GrpcRegistryClient) Target() string {
	return c.target
}

func (c *GrpcRegistryClient) Namespace() string {
	return c.namespace
}

// WithNamespace returns a shallow clone sharing the underlying gRPC connection
// but targeting a different namespace. Calling Close on the clone is a no-op.
func (c *GrpcRegistryClient) WithNamespace(namespace string) *GrpcRegistryClient {
	return &GrpcRegistryClient{
		target:    c.target,
		namespace: strings.TrimSpace(namespace),
		auth:      c.auth,
		timeout:   c.timeout,
		conn:      c.conn,
		ownsConn:  false,
		stub:      c.stub,
	}
}

// Ping verifies that the gRPC registry server is reachable and enters READY state.
func (c *GrpcRegistryClient) Ping(ctx context.Context) error {
	if c.conn == nil {
		return fmt.Errorf("registry client: connection is closed")
	}

	pingCtx, cancel := c.withTimeout(ctx)
	defer cancel()

	c.conn.Connect()

	for {
		state := c.conn.GetState()
		switch state {
		case connectivity.Ready:
			return nil
		case connectivity.Shutdown:
			return fmt.Errorf("registry client: connection to %s is shut down", c.target)
		}

		if !c.conn.WaitForStateChange(pingCtx, state) {
			return fmt.Errorf("registry client: ping %s: %w", c.target, pingCtx.Err())
		}
	}
}

func (c *GrpcRegistryClient) Check(ctx context.Context, hashes []string) ([]string, error) {
	if len(hashes) == 0 {
		return nil, nil
	}

	callCtx, cancel := c.prepareCallContext(ctx)
	defer cancel()

	resp, err := c.stub.Check(callCtx, &pb.CheckRequest{Hashes: hashes})
	if err != nil {
		return nil, fmt.Errorf("fail to check hashes: %w", err)
	}

	return append([]string(nil), resp.GetMissingHashes()...), nil
}

func (c *GrpcRegistryClient) Get(ctx context.Context, hashes []string) ([]object.Block, error) {
	if len(hashes) == 0 {
		return nil, nil
	}

	callCtx, cancel := c.prepareCallContext(ctx)
	defer cancel()

	resp, err := c.stub.Get(callCtx, &pb.GetRequest{Hashes: hashes})
	if err != nil {
		return nil, fmt.Errorf("fail to get blocks: %w", err)
	}

	pbBlocks := resp.GetBlocks()
	out := make([]object.Block, len(pbBlocks))
	for i, b := range pbBlocks {
		out[i] = object.Block{
			Hash: b.GetHash(),
			Data: append([]byte(nil), b.GetData()...),
		}
	}

	return out, nil
}

// GetBlock fetches a single block's raw bytes. Satisfies qall-runner's blockstore.BlockRegistry.
func (c *GrpcRegistryClient) GetBlock(ctx context.Context, hash string) ([]byte, error) {
	hash = strings.TrimSpace(hash)
	if hash == "" {
		return nil, fmt.Errorf("%w: block hash is required", ErrInvalidArgument)
	}

	blocks, err := c.Get(ctx, []string{hash})
	if err != nil {
		return nil, err
	}

	for _, b := range blocks {
		if b.Hash == hash {
			return b.Data, nil
		}
	}

	if len(blocks) == 1 && blocks[0].Hash == "" {
		return blocks[0].Data, nil
	}

	return nil, fmt.Errorf("%w: %s", ErrBlockNotFound, hash)
}

func (c *GrpcRegistryClient) Push(ctx context.Context, blocks []object.Block) (int, error) {
	if len(blocks) == 0 {
		return 0, nil
	}

	pbBlocks := make([]*pb.Block, len(blocks))
	for i, b := range blocks {
		pbBlocks[i] = &pb.Block{
			Hash: b.Hash,
			Data: b.Data,
		}
	}

	callCtx, cancel := c.prepareCallContext(ctx)
	defer cancel()

	resp, err := c.stub.Push(callCtx, &pb.PushRequest{Blocks: pbBlocks})
	if err != nil {
		return 0, fmt.Errorf("fail to push blocks: %w", err)
	}

	return int(resp.GetWrittenBlocksCount()), nil
}

func (c *GrpcRegistryClient) Tag(ctx context.Context, tag object.Tag) (string, error) {
	if strings.TrimSpace(tag.Name) == "" || strings.TrimSpace(tag.Version) == "" || strings.TrimSpace(tag.RootHash) == "" {
		return "", fmt.Errorf("%w: tag name, version, and root_hash are required", ErrInvalidArgument)
	}

	callCtx, cancel := c.prepareCallContext(ctx)
	defer cancel()

	resp, err := c.stub.Tag(callCtx, &pb.TagRequest{
		Tag: &pb.Tag{
			Name:     tag.Name,
			Version:  tag.Version,
			RootHash: tag.RootHash,
		},
	})
	if err != nil {
		return "", fmt.Errorf("fail to tag %s:%s: %w", tag.Name, tag.Version, err)
	}

	return resp.GetUri(), nil
}

func (c *GrpcRegistryClient) Resolve(ctx context.Context, name, version string) (string, error) {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(version) == "" {
		return "", fmt.Errorf("%w: tag name and version are required", ErrInvalidArgument)
	}

	callCtx, cancel := c.prepareCallContext(ctx)
	defer cancel()

	resp, err := c.stub.Resolve(callCtx, &pb.ResolveRequest{
		Name:    name,
		Version: version,
	})
	if err != nil {
		return "", fmt.Errorf("fail to resolve tag %s:%s: %w", name, version, err)
	}

	return resp.GetRootHash(), nil
}

func (c *GrpcRegistryClient) ListTags(ctx context.Context, name string) ([]object.Tag, error) {
	callCtx, cancel := c.prepareCallContext(ctx)
	defer cancel()

	resp, err := c.stub.ListTags(callCtx, &pb.ListTagsRequest{Name: name})
	if err != nil {
		return nil, fmt.Errorf("fail to list tags for %s: %w", name, err)
	}

	pbTags := resp.GetTags()
	out := make([]object.Tag, len(pbTags))
	for i, t := range pbTags {
		out[i] = object.Tag{
			Name:     t.GetName(),
			Version:  t.GetVersion(),
			RootHash: t.GetRootHash(),
		}
	}

	return out, nil
}

func (c *GrpcRegistryClient) Untag(ctx context.Context, name, version string) (bool, error) {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(version) == "" {
		return false, fmt.Errorf("%w: tag name and version are required", ErrInvalidArgument)
	}

	callCtx, cancel := c.prepareCallContext(ctx)
	defer cancel()

	resp, err := c.stub.Untag(callCtx, &pb.UntagRequest{
		Name:    name,
		Version: version,
	})
	if err != nil {
		return false, fmt.Errorf("fail to untag %s:%s: %w", name, version, err)
	}

	return resp.GetDeleted(), nil
}

func (c *GrpcRegistryClient) Close() error {
	if c.conn != nil && c.ownsConn {
		return c.conn.Close()
	}

	return nil
}

func (c *GrpcRegistryClient) prepareCallContext(ctx context.Context) (context.Context, context.CancelFunc) {
	callCtx, cancel := c.withTimeout(ctx)

	var pairs []string

	if c.namespace != "" {
		pairs = append(pairs, HeaderNamespace, c.namespace)
	}

	if c.auth != nil {
		switch {
		case strings.TrimSpace(c.auth.HeaderName) != "" && c.auth.HeaderValue != "":
			pairs = append(pairs, strings.ToLower(strings.TrimSpace(c.auth.HeaderName)), c.auth.HeaderValue)
		case c.auth.Token != "":
			pairs = append(pairs, "authorization", "Bearer "+c.auth.Token)
		case c.auth.Username != "" || c.auth.Password != "":
			creds := base64.StdEncoding.EncodeToString([]byte(c.auth.Username + ":" + c.auth.Password))
			pairs = append(pairs, "authorization", "Basic "+creds)
		}
	}

	if len(pairs) > 0 {
		callCtx = metadata.AppendToOutgoingContext(callCtx, pairs...)
	}

	return callCtx, cancel
}

func (c *GrpcRegistryClient) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, hasDeadline := ctx.Deadline(); hasDeadline || c.timeout <= 0 {
		return ctx, func() {}
	}

	return context.WithTimeout(ctx, c.timeout)
}

func normalizeTarget(raw string) string {
	t := strings.TrimSpace(raw)
	for _, prefix := range []string{"grpc://", "grpcs://", "http://", "https://"} {
		if strings.HasPrefix(strings.ToLower(t), prefix) {
			t = t[len(prefix):]
			break
		}
	}

	return strings.TrimRight(t, "/")
}
