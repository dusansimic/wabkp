package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	connect "connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/export"
)

const (
	defaultExportListSize = 50
	maxExportListSize     = 200
	maxExportChats        = 500
	// allContentKinds has the bits of all 8 message kinds.
	allContentKinds = 1<<8 - 1
)

// ExportManager creates and deletes exports. export.Service does.
type ExportManager interface {
	Create(ctx context.Context, p export.CreateParams) (sqlcgen.AppExport, error)
	Delete(ctx context.Context, id int64) error
}

// ExportService implements wabkp.v1.ExportService.
type ExportService struct {
	wabkpv1connect.UnimplementedExportServiceHandler
	Exports ExportManager
	Queries *sqlcgen.Queries
}

var _ wabkpv1connect.ExportServiceHandler = ExportService{}

var exportFormatNames = map[wabkpv1.ExportFormat]export.Format{
	wabkpv1.ExportFormat_EXPORT_FORMAT_JSON: export.FormatJSON,
	wabkpv1.ExportFormat_EXPORT_FORMAT_TXT:  export.FormatTXT,
	wabkpv1.ExportFormat_EXPORT_FORMAT_HTML: export.FormatHTML,
}

var exportFormatFromName = map[export.Format]wabkpv1.ExportFormat{
	export.FormatJSON: wabkpv1.ExportFormat_EXPORT_FORMAT_JSON,
	export.FormatTXT:  wabkpv1.ExportFormat_EXPORT_FORMAT_TXT,
	export.FormatHTML: wabkpv1.ExportFormat_EXPORT_FORMAT_HTML,
}

var exportStateFromName = map[string]wabkpv1.ExportState{
	"queued":  wabkpv1.ExportState_EXPORT_STATE_QUEUED,
	"running": wabkpv1.ExportState_EXPORT_STATE_RUNNING,
	"done":    wabkpv1.ExportState_EXPORT_STATE_DONE,
	"failed":  wabkpv1.ExportState_EXPORT_STATE_FAILED,
}

// CreateExport checks the request and queues an export.
func (s ExportService) CreateExport(ctx context.Context, req *wabkpv1.CreateExportRequest) (*wabkpv1.CreateExportResponse, error) {
	var ids []int64
	for _, id := range req.GetChatIds() {
		if id <= 0 {
			return nil, connect.NewError(connect.CodeInvalidArgument, "invalid chat ID")
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, "select at least one chat")
	}
	if len(ids) > maxExportChats {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Sprintf("at most %d chats per export", maxExportChats))
	}
	var formats []export.Format
	for _, f := range req.GetFormats() {
		name, ok := exportFormatNames[f]
		if !ok {
			return nil, connect.NewError(connect.CodeInvalidArgument, "unknown format")
		}
		if !slices.Contains(formats, name) {
			formats = append(formats, name)
		}
	}
	if len(formats) == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, "select at least one format")
	}
	mask := 0
	for _, k := range req.GetKinds() {
		switch {
		case k == wabkpv1.ContentKind_CONTENT_KIND_PROFILE_PICTURES:
			// Not a message kind. Ignored.
		case k >= wabkpv1.ContentKind_CONTENT_KIND_TEXT && k <= wabkpv1.ContentKind_CONTENT_KIND_STICKERS:
			mask |= 1 << (int(k) - 1)
		default:
			return nil, connect.NewError(connect.CodeInvalidArgument, "unknown content kind")
		}
	}
	if len(req.GetKinds()) == 0 {
		mask = allContentKinds
	}
	if mask == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, "select at least one content kind")
	}
	var from, to time.Time
	if req.GetFrom() != nil {
		from = req.GetFrom().AsTime()
	}
	if req.GetTo() != nil {
		to = req.GetTo().AsTime()
	}
	if !from.IsZero() && !to.IsZero() && to.Before(from) {
		return nil, connect.NewError(connect.CodeInvalidArgument, "the end of the range is before its start")
	}

	loc, err := export.LoadZone(req.GetTimeZone())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
	}

	chats, err := s.Queries.ListChatsByIDs(ctx, ids)
	if err != nil {
		return nil, internalErr(err)
	}
	if len(chats) != len(ids) {
		return nil, connect.NewError(connect.CodeNotFound, "a chat does not exist")
	}
	row, err := s.Exports.Create(ctx, export.CreateParams{ChatIDs: ids, Formats: formats, ContentKinds: mask, From: from, To: to, TimeZone: loc.String()})
	if err != nil {
		return nil, internalErr(err)
	}
	names := map[int64]string{}
	for _, c := range chats {
		names[c.ID] = c.Name
	}
	return &wabkpv1.CreateExportResponse{Export: exportToProto(row, names)}, nil
}

// ListExports returns the exports, newest first.
func (s ExportService) ListExports(ctx context.Context, req *wabkpv1.ListExportsRequest) (*wabkpv1.ListExportsResponse, error) {
	limit := int(req.GetLimit())
	switch {
	case limit < 0:
		return nil, connect.NewError(connect.CodeInvalidArgument, "limit must not be negative")
	case limit == 0:
		limit = defaultExportListSize
	case limit > maxExportListSize:
		limit = maxExportListSize
	}
	rows, err := s.Queries.ListExports(ctx, int32(limit))
	if err != nil {
		return nil, internalErr(err)
	}
	var ids []int64
	for _, r := range rows {
		ids = append(ids, r.ChatIds...)
	}
	names, err := s.chatNames(ctx, ids)
	if err != nil {
		return nil, internalErr(err)
	}
	out := &wabkpv1.ListExportsResponse{Exports: make([]*wabkpv1.Export, len(rows))}
	for i, r := range rows {
		out.Exports[i] = exportToProto(r, names)
	}
	return out, nil
}

// GetExport returns one export.
func (s ExportService) GetExport(ctx context.Context, req *wabkpv1.GetExportRequest) (*wabkpv1.GetExportResponse, error) {
	row, err := s.Queries.GetExport(ctx, req.GetId())
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, connect.NewError(connect.CodeNotFound, "export not found")
	}
	if err != nil {
		return nil, internalErr(err)
	}
	names, err := s.chatNames(ctx, row.ChatIds)
	if err != nil {
		return nil, internalErr(err)
	}
	return &wabkpv1.GetExportResponse{Export: exportToProto(row, names)}, nil
}

// DeleteExport deletes an export and its ZIP.
func (s ExportService) DeleteExport(ctx context.Context, req *wabkpv1.DeleteExportRequest) (*wabkpv1.DeleteExportResponse, error) {
	err := s.Exports.Delete(ctx, req.GetId())
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, connect.NewError(connect.CodeNotFound, "export not found")
	}
	if err != nil {
		return nil, internalErr(err)
	}
	return &wabkpv1.DeleteExportResponse{}, nil
}

func (s ExportService) chatNames(ctx context.Context, ids []int64) (map[int64]string, error) {
	out := map[int64]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.Queries.ListChatsByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, c := range rows {
		out[c.ID] = c.Name
	}
	return out, nil
}

func exportToProto(r sqlcgen.AppExport, names map[int64]string) *wabkpv1.Export {
	out := &wabkpv1.Export{
		Id:              r.ID,
		State:           exportStateFromName[r.State],
		Error:           r.Error,
		SizeBytes:       r.Size,
		ChatsDone:       r.ChatsDone,
		MessagesWritten: r.MessagesWritten,
		MediaWritten:    r.MediaWritten,
		CreatedAt:       timestamppb.New(r.CreatedAt.Time),
		TimeZone:        r.TimeZone,
	}
	for _, id := range r.ChatIds {
		out.Chats = append(out.Chats, &wabkpv1.ExportChat{Id: id, Name: names[id]})
	}
	for _, f := range r.Formats {
		out.Formats = append(out.Formats, exportFormatFromName[export.Format(f)])
	}
	for i, k := range contentKinds {
		if int(r.ContentKinds)&(1<<i) != 0 {
			out.Kinds = append(out.Kinds, k)
		}
	}
	if r.FromTs.Valid {
		out.From = timestamppb.New(r.FromTs.Time)
	}
	if r.ToTs.Valid {
		out.To = timestamppb.New(r.ToTs.Time)
	}
	if r.ExpiresAt.Valid {
		out.ExpiresAt = timestamppb.New(r.ExpiresAt.Time)
	}
	if r.State == "done" {
		out.DownloadPath = "/files/exports/" + strconv.FormatInt(r.ID, 10)
	}
	return out
}
