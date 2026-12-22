package tests

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/test/bufconn"

	"github.com/qall-project/qall-data/go/pkg/object"
	"github.com/qall-project/qall-registry/client/go/pkg/api"
	pb "github.com/qall-project/qall-registry/client/go/pkg/api/protobuf/registry_api_v1"
)

type fakeRegistryServer struct {
	pb.UnimplementedApiServer

	mu     sync.Mutex
	blocks map[string][]byte
	tags   map[string]map[string]string // name -> version -> root_hash
	lastMD metadata.MD
}

func newFakeRegistryServer() *fakeRegistryServer {
	return &fakeRegistryServer{
		blocks: make(map[string][]byte),
		tags:   make(map[string]map[string]string),
	}
}

func (s *fakeRegistryServer) captureMD(ctx context.Context) {
	md, _ := metadata.FromIncomingContext(ctx)
	s.lastMD = md.Copy()
}

func (s *fakeRegistryServer) Check(ctx context.Context, req *pb.CheckRequest) (*pb.CheckResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captureMD(ctx)

	var missing []string
	for _, h := range req.GetHashes() {
		if _, ok := s.blocks[h]; !ok {
			missing = append(missing, h)
		}
	}

	return &pb.CheckResponse{MissingHashes: missing}, nil
}

func (s *fakeRegistryServer) Get(ctx context.Context, req *pb.GetRequest) (*pb.GetResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captureMD(ctx)

	var out []*pb.Block
	for _, h := range req.GetHashes() {
		if data, ok := s.blocks[h]; ok {
			out = append(out, &pb.Block{Hash: h, Data: data})
		}
	}

	return &pb.GetResponse{Blocks: out}, nil
}

func (s *fakeRegistryServer) Push(ctx context.Context, req *pb.PushRequest) (*pb.PushResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captureMD(ctx)

	var written int32
	for _, b := range req.GetBlocks() {
		if _, exists := s.blocks[b.GetHash()]; !exists {
			s.blocks[b.GetHash()] = append([]byte(nil), b.GetData()...)
			written++
		}
	}

	return &pb.PushResponse{WrittenBlocksCount: written}, nil
}

func (s *fakeRegistryServer) Tag(ctx context.Context, req *pb.TagRequest) (*pb.TagResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captureMD(ctx)

	t := req.GetTag()
	if s.tags[t.GetName()] == nil {
		s.tags[t.GetName()] = make(map[string]string)
	}
	s.tags[t.GetName()][t.GetVersion()] = t.GetRootHash()

	return &pb.TagResponse{Uri: t.GetName() + ":" + t.GetVersion()}, nil
}

func (s *fakeRegistryServer) Resolve(ctx context.Context, req *pb.ResolveRequest) (*pb.ResolveResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captureMD(ctx)

	return &pb.ResolveResponse{RootHash: s.tags[req.GetName()][req.GetVersion()]}, nil
}

func (s *fakeRegistryServer) ListTags(ctx context.Context, req *pb.ListTagsRequest) (*pb.ListTagsResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captureMD(ctx)

	var out []*pb.Tag
	for version, root := range s.tags[req.GetName()] {
		out = append(out, &pb.Tag{
			Name:     req.GetName(),
			Version:  version,
			RootHash: root,
		})
	}

	return &pb.ListTagsResponse{Tags: out}, nil
}

func (s *fakeRegistryServer) Untag(ctx context.Context, req *pb.UntagRequest) (*pb.UntagResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captureMD(ctx)

	versions := s.tags[req.GetName()]
	if _, ok := versions[req.GetVersion()]; !ok {
		return &pb.UntagResponse{Deleted: false}, nil
	}

	delete(versions, req.GetVersion())
	return &pb.UntagResponse{Deleted: true}, nil
}

func startTestServer(t *testing.T) (*fakeRegistryServer, *grpc.ClientConn) {
	t.Helper()

	lis := bufconn.Listen(1024 * 1024)
	srv := grpc.NewServer()
	fake := newFakeRegistryServer()
	pb.RegisterApiServer(srv, fake)

	go func() {
		_ = srv.Serve(lis)
	}()

	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		srv.Stop()
		t.Fatalf("create bufconn client: %v", err)
	}

	t.Cleanup(func() {
		_ = conn.Close()
		srv.Stop()
		_ = lis.Close()
	})

	return fake, conn
}

func TestGrpcRegistryClient_FullLifecycleAndPing(t *testing.T) {
	_, conn := startTestServer(t)

	c, err := registry.NewGrpcRegistryClient(registry.Config{Conn: conn})
	if err != nil {
		t.Fatalf("NewGrpcRegistryClient failed: %v", err)
	}
	defer c.Close()

	ctx := context.Background()

	if err := c.Ping(ctx); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}

	// Push + Check + Get + GetBlock
	written, err := c.Push(ctx, []object.Block{
		{Hash: "bafyreia", Data: []byte("payload-a")},
		{Hash: "bafyreib", Data: []byte("payload-b")},
	})
	if err != nil || written != 2 {
		t.Fatalf("Push failed: written=%d err=%v", written, err)
	}

	missing, err := c.Check(ctx, []string{"bafyreia", "bafyreimissing"})
	if err != nil || !slices.Equal(missing, []string{"bafyreimissing"}) {
		t.Fatalf("unexpected Check result: missing=%v err=%v", missing, err)
	}

	got, err := c.Get(ctx, []string{"bafyreia", "bafyreib"})
	if err != nil || len(got) != 2 {
		t.Fatalf("Get failed: len=%d err=%v", len(got), err)
	}

	data, err := c.GetBlock(ctx, "bafyreia")
	if err != nil || string(data) != "payload-a" {
		t.Fatalf("GetBlock failed: data=%q err=%v", string(data), err)
	}

	if _, err := c.GetBlock(ctx, "bafyreimissing"); !errors.Is(err, registry.ErrBlockNotFound) {
		t.Fatalf("expected ErrBlockNotFound, got %v", err)
	}

	// Tag + Resolve + ListTags + Untag
	uri, err := c.Tag(ctx, object.Tag{Name: "my-wf", Version: "v1", RootHash: "bafyreia"})
	if err != nil || uri != "my-wf:v1" {
		t.Fatalf("Tag failed: uri=%q err=%v", uri, err)
	}

	root, err := c.Resolve(ctx, "my-wf", "v1")
	if err != nil || root != "bafyreia" {
		t.Fatalf("Resolve failed: root=%q err=%v", root, err)
	}

	tags, err := c.ListTags(ctx, "my-wf")
	if err != nil || len(tags) != 1 || tags[0].RootHash != "bafyreia" {
		t.Fatalf("ListTags failed: tags=%+v err=%v", tags, err)
	}

	deleted, err := c.Untag(ctx, "my-wf", "v1")
	if err != nil || !deleted {
		t.Fatalf("Untag failed: deleted=%v err=%v", deleted, err)
	}
}

func TestGrpcRegistryClient_AuthAndNamespaceMetadata(t *testing.T) {
	fake, conn := startTestServer(t)
	ctx := context.Background()

	// 1. Bearer token + namespace
	cBearer, err := registry.NewGrpcRegistryClient(registry.Config{
		Conn:      conn,
		Namespace: "team-quantum",
		Auth:      &registry.BlockRegistryAuth{Token: "secret-tok"},
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := cBearer.Check(ctx, []string{"h1"}); err != nil {
		t.Fatal(err)
	}

	if got := fake.lastMD.Get("authorization"); !slices.Equal(got, []string{"Bearer secret-tok"}) {
		t.Fatalf("expected Bearer auth header, got %v", got)
	}
	if got := fake.lastMD.Get(registry.HeaderNamespace); !slices.Equal(got, []string{"team-quantum"}) {
		t.Fatalf("expected namespace header, got %v", got)
	}

	// 2. WithNamespace override shares connection
	cOtherNS := cBearer.WithNamespace("team-ai")
	if _, err := cOtherNS.Check(ctx, []string{"h1"}); err != nil {
		t.Fatal(err)
	}
	if got := fake.lastMD.Get(registry.HeaderNamespace); !slices.Equal(got, []string{"team-ai"}) {
		t.Fatalf("expected overridden namespace header, got %v", got)
	}

	// 3. Basic auth
	cBasic, err := registry.NewGrpcRegistryClient(registry.Config{
		Conn: conn,
		Auth: &registry.BlockRegistryAuth{Username: "alice", Password: "pwd"},
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := cBasic.Check(ctx, []string{"h1"}); err != nil {
		t.Fatal(err)
	}

	wantBasic := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:pwd"))
	if got := fake.lastMD.Get("authorization"); !slices.Equal(got, []string{wantBasic}) {
		t.Fatalf("expected Basic auth header %q, got %v", wantBasic, got)
	}

	// 4. Custom header takes precedence
	cCustom, err := registry.NewGrpcRegistryClient(registry.Config{
		Conn: conn,
		Auth: &registry.BlockRegistryAuth{
			Token:       "ignored",
			HeaderName:  "X-API-Key",
			HeaderValue: "k-123",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := cCustom.Check(ctx, []string{"h1"}); err != nil {
		t.Fatal(err)
	}

	if got := fake.lastMD.Get("x-api-key"); !slices.Equal(got, []string{"k-123"}) {
		t.Fatalf("expected custom header x-api-key, got %v", got)
	}
}

func TestGrpcRegistryClient_ValidationAndPingTimeout(t *testing.T) {
	if _, err := registry.NewGrpcRegistryClient(registry.Config{}); !errors.Is(err, registry.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for empty URL, got %v", err)
	}

	c, err := registry.NewGrpcRegistryClient(registry.Config{
		URL:      "127.0.0.1:1",
		Insecure: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	pingCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	if err := c.Ping(pingCtx); err == nil {
		t.Fatal("expected Ping to unreachable server to fail")
	}
}
