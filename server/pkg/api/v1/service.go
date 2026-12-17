package v1

import (
	"context"

	pb "github.com/qall-project/qall-registry/server/pkg/api/protobuf/registry_api_v1"
	"github.com/qall-project/qall-registry/server/pkg/core"
	"google.golang.org/protobuf/types/known/emptypb"
)

type Service struct {
	pb.UnimplementedApiServer
	core    *core.RegistryCore
	version string
}

func NewService(core *core.RegistryCore) *Service {
	return &Service{
		core:    core,
		version: "v1",
	}
}

func (s *Service) GetServiceInfo(_ context.Context, _ *emptypb.Empty) (*pb.RegistryInfo, error) {
	return &pb.RegistryInfo{
		Name:    "qall-registry",
		Version: s.version,
	}, nil
}
