package v1

import (
	"context"

	pb "github.com/qall-project/qall-registry/server/pkg/api/protobuf/registry_api_v1"
	"github.com/qall-project/qall-registry/server/pkg/object"
)

func (s *Service) Check(ctx context.Context, req *pb.CheckRequest) (*pb.CheckResponse, error) {
	missing, err := s.core.CheckBlocks(ctx, req.Hashes)

	if err != nil {
		return nil, err
	}

	return &pb.CheckResponse{MissingHashes: missing, TotalCount: int32(len(missing))}, nil
}

func (s *Service) Push(ctx context.Context, req *pb.PushRequest) (*pb.PushResponse, error) {
	coreBlocks := make([]object.Block, len(req.Blocks))

	for i, b := range req.Blocks {
		coreBlocks[i] = object.Block{Hash: b.Hash, Data: b.Data}
	}

	written_blocks_count, err := s.core.PushBlocks(ctx, coreBlocks)

	if err != nil {
		return nil, err
	}

	return &pb.PushResponse{WrittenBlocksCount: written_blocks_count}, nil
}

func (s *Service) Get(ctx context.Context, req *pb.GetRequest) (*pb.GetResponse, error) {
	blocks, err := s.core.GetBlocks(ctx, req.Hashes)

	if err != nil {
		return nil, err
	}

	pbBlocks := make([]*pb.Block, len(blocks))

	for i, b := range blocks {
		pbBlocks[i] = &pb.Block{Hash: b.Hash, Data: b.Data}
	}

	pbResp := &pb.GetResponse{Blocks: pbBlocks, TotalCount: int32(len(pbBlocks))}

	return pbResp, nil
}
