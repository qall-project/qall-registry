package v1

import (
	"context"

	pb "github.com/qall-project/qall-registry/server/pkg/api/protobuf/registry_api_v1"
	"github.com/qall-project/qall-registry/server/pkg/object"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (s *Service) Tag(ctx context.Context, req *pb.TagRequest) (*pb.TagResponse, error) {
	if req.Tag == nil {
		return nil, status.Error(codes.InvalidArgument, "tag is required")
	}

	tag := object.Tag{
		Name:     req.Tag.Name,
		Version:  req.Tag.Version,
		RootHash: req.Tag.RootHash,
	}

	uri, err := s.core.Tag(ctx, tag)
	if err != nil {
		return nil, err
	}

	return &pb.TagResponse{Uri: uri}, nil
}

func (s *Service) Resolve(ctx context.Context, req *pb.ResolveRequest) (*pb.ResolveResponse, error) {
	rootHash, found, err := s.core.Resolve(ctx, req.Name, req.Version)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, status.Errorf(codes.NotFound, "tag %s:%s not found", req.Name, req.Version)
	}

	return &pb.ResolveResponse{RootHash: rootHash}, nil
}

func (s *Service) ListTags(ctx context.Context, req *pb.ListTagsRequest) (*pb.ListTagsResponse, error) {
	tags, err := s.core.ListTags(ctx, req.Name)
	if err != nil {
		return nil, err
	}

	pbVersions := make([]*pb.Tag, len(tags))
	for i, t := range tags {
		pbVersions[i] = &pb.Tag{Name: t.Name, Version: t.Version, RootHash: t.RootHash}
	}

	return &pb.ListTagsResponse{Tags: pbVersions, TotalCount: int32(len(pbVersions))}, nil
}

func (s *Service) Untag(ctx context.Context, req *pb.UntagRequest) (*pb.UntagResponse, error) {
	deleted, err := s.core.Untag(ctx, req.Name, req.Version)
	if err != nil {
		return nil, err
	}

	return &pb.UntagResponse{Deleted: deleted}, nil
}
