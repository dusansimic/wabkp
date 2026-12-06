// Package api holds the Connect service handlers.
package api

import (
	"context"

	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/version"
)

// SystemService implements wabkp.v1.SystemService.
type SystemService struct {
	wabkpv1connect.UnimplementedSystemServiceHandler
}

// GetVersion returns build information.
func (SystemService) GetVersion(context.Context, *wabkpv1.GetVersionRequest) (*wabkpv1.GetVersionResponse, error) {
	return &wabkpv1.GetVersionResponse{
		Version:   version.Version,
		Commit:    version.Commit,
		GoVersion: version.GoVersion(),
	}, nil
}
