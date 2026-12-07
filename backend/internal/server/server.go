// Package server builds the HTTP server: Connect API, health probes and the SPA.
package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/api"
	"github.com/dusansimic/wabkp/backend/internal/auth"
	"github.com/dusansimic/wabkp/backend/internal/wa"
	"github.com/dusansimic/wabkp/backend/internal/web"
)

// Pinger checks one dependency.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Deps are the dependencies checked by /readyz.
type Deps struct {
	DB Pinger
	S3 Pinger
	// Auth checks sessions. Required.
	Auth *auth.Service
	// WA manages the WhatsApp accounts. Required.
	WA *wa.Manager
	// Accounts reads the accounts. Required.
	Accounts wa.AccountStore
	// Queries reads the app tables (chats). Required.
	Queries *sqlcgen.Queries
	// Names queues the reload of chat names. Required.
	Names api.NameRefresher
	// Messages reads the messages of a chat. Required.
	Messages api.ChatReader
	// Jobs runs the backup jobs. Required.
	Jobs api.JobManager
	// Exports creates and deletes exports. Required.
	Exports api.ExportManager
	// Objects opens stored objects for /files routes. Required.
	Objects api.ObjectOpener
	// Done is closed when the server shuts down. It ends the progress streams.
	Done <-chan struct{}
	// ProgressInterval is the time between two pushes of WatchProgress. Default 2 seconds.
	ProgressInterval time.Duration
	// TrustedProxies are the reverse proxies whose X-Forwarded-For is used.
	TrustedProxies []netip.Prefix
	Log            *slog.Logger
}

// New returns the root HTTP handler.
func New(deps Deps) http.Handler {
	mux := http.NewServeMux()

	rpc := connect.NewServer(deps.Auth.Interceptor())
	wabkpv1connect.RegisterSystemServiceHandler(rpc, api.SystemService{Queries: deps.Queries})
	wabkpv1connect.RegisterMessageServiceHandler(rpc, api.MessageService{Queries: deps.Queries, Reader: deps.Messages})
	wabkpv1connect.RegisterAuthServiceHandler(rpc, api.AuthService{Auth: deps.Auth, TrustedProxies: deps.TrustedProxies})
	wabkpv1connect.RegisterAccountServiceHandler(rpc, api.AccountService{Manager: deps.WA, Accounts: deps.Accounts, Log: deps.Log})
	wabkpv1connect.RegisterChatServiceHandler(rpc, api.ChatService{Queries: deps.Queries, Accounts: deps.Accounts, Names: deps.Names})
	wabkpv1connect.RegisterBackupServiceHandler(rpc, api.BackupService{
		Jobs: deps.Jobs, Queries: deps.Queries, Done: deps.Done, ProgressInterval: deps.ProgressInterval,
	})
	wabkpv1connect.RegisterExportServiceHandler(rpc, api.ExportService{Exports: deps.Exports, Queries: deps.Queries})
	connecthttp.Mount(mux, rpc)

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /readyz", readyz(deps))

	// Plain routes under /files/ need a session.
	mux.Handle("GET /files/media/{id}", deps.Auth.RequireSession(api.MediaFiles{
		Queries: deps.Queries, Objects: deps.Objects, Log: deps.Log,
	}))
	mux.Handle("GET /files/exports/{id}", deps.Auth.RequireSession(api.ExportFiles{
		Queries: deps.Queries, Objects: deps.Objects, Log: deps.Log,
	}))

	mux.Handle("/", web.Handler())
	return mux
}

func readyz(deps Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()

		checks := map[string]string{}
		ok := true
		for name, p := range map[string]Pinger{"database": deps.DB, "storage": deps.S3} {
			if err := p.Ping(ctx); err != nil {
				checks[name] = err.Error()
				ok = false
			} else {
				checks[name] = "ok"
			}
		}
		status := http.StatusOK
		if !ok {
			status = http.StatusServiceUnavailable
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": ok, "checks": checks})
	}
}
