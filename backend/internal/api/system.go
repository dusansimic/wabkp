// Package api holds the Connect service handlers.
package api

import (
	"context"
	"strings"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/version"
)

// SystemService implements wabkp.v1.SystemService.
type SystemService struct {
	wabkpv1connect.UnimplementedSystemServiceHandler
	// Queries reads the storage statistics. Needed for GetStorageStats only.
	Queries *sqlcgen.Queries
}

// GetVersion returns build information.
func (SystemService) GetVersion(context.Context, *wabkpv1.GetVersionRequest) (*wabkpv1.GetVersionResponse, error) {
	return &wabkpv1.GetVersionResponse{
		Version:   version.Version,
		Commit:    version.Commit,
		GoVersion: version.GoVersion(),
	}, nil
}

// GetStorageStats returns the size of messages (staged and sealed), media and
// the history inbox.
func (s SystemService) GetStorageStats(ctx context.Context, req *wabkpv1.GetStorageStatsRequest) (*wabkpv1.GetStorageStatsResponse, error) {
	acct := req.GetAccountId()
	staged, err := s.Queries.StatsStagedMessages(ctx, acct)
	if err != nil {
		return nil, internalErr(err)
	}
	segs, err := s.Queries.StatsSegments(ctx, acct)
	if err != nil {
		return nil, internalErr(err)
	}
	kinds, err := s.Queries.StatsMediaByKind(ctx, acct)
	if err != nil {
		return nil, internalErr(err)
	}
	states, err := s.Queries.StatsMediaStates(ctx, acct)
	if err != nil {
		return nil, internalErr(err)
	}
	inbox, err := s.Queries.StatsInbox(ctx, acct)
	if err != nil {
		return nil, internalErr(err)
	}
	out := &wabkpv1.GetStorageStatsResponse{
		StagedMessages:     staged.Messages,
		StagedBytes:        staged.Bytes,
		SealedMessages:     segs.Messages,
		SegmentCount:       segs.Segments,
		SegmentRawBytes:    segs.RawBytes,
		SegmentStoredBytes: segs.StoredBytes,
		MessageRawBytes:    staged.Bytes + segs.RawBytes,
		MessageStoredBytes: staged.Bytes + segs.StoredBytes,
		MediaStateCounts:   make(map[string]int64, len(states)),
		InboxBlobCount:     inbox.Blobs,
		InboxRawBytes:      inbox.RawBytes,
		InboxStoredBytes:   inbox.StoredBytes,
	}
	if out.MessageStoredBytes > 0 {
		out.CompressionRatio = float64(out.MessageRawBytes) / float64(out.MessageStoredBytes)
	}
	for _, k := range kinds {
		out.Media = append(out.Media, &wabkpv1.MediaKindStats{
			Kind: mediaKindName(k.Kind), StoredCount: k.StoredCount, StoredBytes: k.StoredBytes,
		})
	}
	for _, st := range states {
		out.MediaStateCounts[st.State] = st.MediaCount
	}
	return out, nil
}

// mediaKindName gives the short name of a message kind number ("image").
func mediaKindName(k int16) string {
	name, ok := archivev1.Kind_name[int32(k)]
	if !ok {
		return "unknown"
	}
	return strings.ToLower(strings.TrimPrefix(name, "KIND_"))
}
