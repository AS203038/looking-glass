package grpc

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/AS203038/looking-glass/pkg/communities"
	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
)

var (
	communityResolver atomic.Pointer[communities.Resolver]
	defaultCommOnce   atomic.Pointer[communities.Resolver]
)

// SetCommunityResolver installs r as the package-wide BGP community decoder.
func SetCommunityResolver(r *communities.Resolver) {
	communityResolver.Store(r)
}

func getCommunityResolver() *communities.Resolver {
	if r := communityResolver.Load(); r != nil {
		return r
	}
	if r := defaultCommOnce.Load(); r != nil {
		return r
	}
	fresh := communities.NewResolver(communities.DefaultOptions(), nil)
	if defaultCommOnce.CompareAndSwap(nil, fresh) {
		return fresh
	}
	return defaultCommOnce.Load()
}

func enrichBGPPaths(ctx context.Context, bp *pb.BGPPaths) {
	if bp == nil {
		return
	}
	if r := getCommunityResolver(); r != nil {
		r.EnrichPaths(ctx, bp)
	}
}

func enrichBGPPathsStream(ctx context.Context, bp *pb.BGPPaths, seen map[string]struct{}) {
	if bp == nil {
		return
	}
	if r := getCommunityResolver(); r != nil {
		r.EnrichPathsExcluding(ctx, bp, seen)
	}
}

// ListCommunityDefinitions returns searchable entries from loaded BGP community definitions.
func (s *LookingGlassService) ListCommunityDefinitions(ctx context.Context, req *pb.ListCommunityDefinitionsRequest) (*pb.ListCommunityDefinitionsResponse, error) {
	start := time.Now()
	logRPCMetaStart("ListCommunityDefinitions",
		slog.String("query", req.GetQuery()),
		slog.Uint64("limit", uint64(req.GetLimit())))

	var defs []*pb.CommunityDefinitionEntry
	if r := getCommunityResolver(); r != nil {
		defs = r.ListDefinitions(req.GetQuery(), int(req.GetLimit()))
	}

	logRPCMetaOK("ListCommunityDefinitions", start, slog.Int("returned", len(defs)))
	return &pb.ListCommunityDefinitionsResponse{
		Definitions: defs,
	}, nil
}
