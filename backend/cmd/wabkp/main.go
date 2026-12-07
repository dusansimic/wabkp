// Command wabkp is the WhatsApp backup server.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"
	_ "time/tzdata" // IANA zones for exports, the image has no zoneinfo

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/archive"
	"github.com/dusansimic/wabkp/backend/internal/auth"
	"github.com/dusansimic/wabkp/backend/internal/config"
	"github.com/dusansimic/wabkp/backend/internal/db"
	"github.com/dusansimic/wabkp/backend/internal/export"
	"github.com/dusansimic/wabkp/backend/internal/history"
	"github.com/dusansimic/wabkp/backend/internal/ingest"
	"github.com/dusansimic/wabkp/backend/internal/jobs"
	"github.com/dusansimic/wabkp/backend/internal/media"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/server"
	"github.com/dusansimic/wabkp/backend/internal/storage"
	"github.com/dusansimic/wabkp/backend/internal/version"
	"github.com/dusansimic/wabkp/backend/internal/wa"
)

const usage = `usage: wabkp <command>

commands:
  serve                     run the server (applies migrations first)
  migrate                   apply database migrations and exit
  user set-password --username NAME
                            set the password of a user (creates the user if it
                            does not exist). Reads the password from the
                            terminal prompt or from stdin.
  healthcheck               check that the local server answers (for the
                            container health check)
  version                   print the version
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return errors.New("missing command")
	}
	switch args[0] {
	case "serve":
		return serve()
	case "migrate":
		return migrate()
	case "user":
		if len(args) > 1 && args[1] == "set-password" {
			return setPassword(args[2:])
		}
		fmt.Fprint(os.Stderr, usage)
		return errors.New("unknown user command")
	case "healthcheck":
		return healthcheck()
	case "version":
		_, _ = fmt.Fprintf(os.Stdout, "wabkp %s (%s)\n", version.Version, version.Commit)
		return nil
	case "-h", "--help", "help":
		_, _ = fmt.Fprint(os.Stdout, usage)
		return nil
	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

// healthcheck asks the local server for /healthz. The distroless image has no
// curl, so the binary does it. HTTP_ADDR gives the port.
func healthcheck() error {
	addr := os.Getenv("WABKP_HTTP_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("WABKP_HTTP_ADDR: %w", err)
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort("127.0.0.1", port) + "/healthz")
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz answered %s", resp.Status)
	}
	return nil
}

func newLogger(cfg *config.Config) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	var h slog.Handler = slog.NewJSONHandler(os.Stderr, opts)
	if cfg.LogFormat == "text" {
		h = slog.NewTextHandler(os.Stderr, opts)
	}
	return slog.New(h)
}

func migrate() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := newLogger(cfg)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	return db.Migrate(ctx, pool, log)
}

func serve() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := newLogger(cfg)
	slog.SetDefault(log)
	// The e2e seam swaps in the fake WhatsApp in a test build. Normally it
	// returns the real factory and changes nothing. It checks first, so a wrong
	// combination of binary and environment stops before any data is touched.
	e2eHooks, err := setupE2E(log, wa.NewWhatsmeowClientFactory(log))
	if err != nil {
		return err
	}
	log.Info("starting", "version", version.Version, "commit", version.Commit, "addr", cfg.HTTPAddr)

	// A soft limit keeps the memory of the process low: the garbage collector
	// works harder when the Go heap comes near it. It is not a hard limit.
	if cfg.MemoryLimitMiB > 0 && os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(int64(cfg.MemoryLimitMiB) << 20)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Only one instance may use a database. WhatsApp device keys live there.
	lock, err := db.AcquireLock(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer lock.Release(context.Background())

	pool, err := db.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	if err := db.Migrate(ctx, pool, log); err != nil {
		return err
	}

	authSvc, err := auth.New(pool, auth.Options{
		SessionTTL:   cfg.SessionTTL,
		IdleTTL:      cfg.SessionIdleTTL,
		CookieSecure: cfg.CookieSecure,
		Log:          log,
	})
	if err != nil {
		return err
	}
	created, err := authSvc.Bootstrap(ctx, cfg.AdminUsername, cfg.AdminPassword)
	if err != nil {
		return fmt.Errorf("bootstrap owner: %w", err)
	}
	if created {
		log.Info("owner created from environment", "username", cfg.AdminUsername)
	}
	// The background work runs on appCtx, not on ctx. A stop signal ends ctx,
	// and the shutdown stops each part in its own order (see below).
	appCtx, appCancel := context.WithCancel(context.WithoutCancel(ctx))
	defer appCancel()
	// bgCtx is for the periodic enqueue loops. They stop before the queue.
	bgCtx, bgCancel := context.WithCancel(appCtx)
	defer bgCancel()
	go authSvc.RunCleanup(bgCtx, time.Hour)

	// WhatsApp. The advisory lock above is held, so no other process uses the
	// device keys. The manager checks this again before it connects.
	wa.ConfigureDevice(cfg.DeviceName)
	waDSN, err := cfg.WhatsmeowDatabaseURL()
	if err != nil {
		return err
	}
	waStore, err := wa.OpenStore(ctx, waDSN, log)
	if err != nil {
		return err
	}
	defer func() { _ = waStore.Close() }()
	accounts := wa.NewPGAccountStore(pool)
	waManager := wa.NewManager(wa.Options{
		Log:       log,
		Accounts:  accounts,
		Devices:   waStore,
		NewClient: e2eHooks.NewClient,
		Guard:     lock,
	})
	e2eHooks.Attach(waManager)

	store := storage.New(cfg)
	if err := store.Ping(ctx); err != nil {
		// Not fatal: /readyz reports the problem and storage may come up later.
		log.Warn("storage is not ready", "error", err)
	}

	// Job queue and ingest. The ingest subscribes to the event router before
	// the manager connects the clients, so no event is missed. The workers
	// start after the migrations.
	jobQueue := queue.New(pool, queue.Options{Log: log})
	ingestSvc, err := ingest.New(ingest.Options{
		Pool: pool, Objects: store, Clients: waManager, Queue: jobQueue, Log: log,
	})
	if err != nil {
		return err
	}
	defer ingestSvc.Close()
	ingestSvc.Subscribe(waManager.Router())
	ingestSvc.RegisterTasks(jobQueue)
	archiveSvc, err := archive.New(archive.Options{Pool: pool, Objects: store, Queue: jobQueue, Log: log})
	if err != nil {
		return err
	}
	archiveSvc.RegisterTasks(jobQueue)

	// History requests, media downloads and the backup jobs. The history
	// fetcher subscribes after the ingest: the ingest stores and stages the
	// answer first, then the waiting job continues.
	historyFetcher := history.New(history.Options{Interval: cfg.HistoryRequestInterval})
	historyFetcher.Subscribe(waManager.Router())
	mediaSvc := media.New(media.Options{
		Pool: pool, Objects: store, Clients: waManager, Accounts: accounts, Queue: jobQueue, Log: log,
		TmpDir: cfg.TmpDir, Concurrency: cfg.MediaConcurrency,
	})
	mediaSvc.Subscribe(waManager.Router())
	mediaSvc.RegisterTasks(jobQueue)
	jobsSvc := jobs.New(jobs.Options{
		Pool: pool, Archive: archiveSvc, Importer: ingestSvc, Media: mediaSvc, Fetcher: historyFetcher,
		Objects: store, Clients: waManager, Accounts: accounts, Queue: jobQueue, Log: log,
	})
	jobsSvc.RegisterTasks(jobQueue)
	exportSvc := export.New(export.Options{
		Pool: pool, Objects: store, Archive: archiveSvc, Queue: jobQueue, Log: log, TTL: cfg.ExportTTL,
	})
	exportSvc.RegisterTasks(jobQueue)
	ingestSvc.SetStagedHook(jobsSvc.OnStaged)
	// The archive hook runs first: it finds the segments through the chats
	// that the ingest hook deletes.
	waManager.OnDelete(archiveSvc.OnAccountDelete)
	waManager.OnDelete(ingestSvc.OnAccountDelete)
	jobQueue.Start(appCtx)
	// On an error return, stop the workers before the database closes.
	defer func() {
		appCancel()
		jobQueue.Wait()
	}()
	go archiveSvc.RunSchedule(bgCtx)
	go mediaSvc.RunSchedule(bgCtx)
	go exportSvc.RunSchedule(bgCtx)
	if err := jobsSvc.Start(appCtx); err != nil {
		return fmt.Errorf("start backup jobs: %w", err)
	}

	if err := waManager.Start(appCtx); err != nil {
		return fmt.Errorf("start whatsapp manager: %w", err)
	}
	defer waManager.Close() // error paths; the normal stop calls it in shutdown

	// streamsDone ends the long streams (backup progress, pairing) when the
	// shutdown starts, so the HTTP server does not wait for them.
	streamsDone := make(chan struct{})
	srv := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: e2eHooks.Wrap(server.New(server.Deps{
			DB: pool, S3: store, Auth: authSvc, WA: waManager, Accounts: accounts,
			Queries: sqlcgen.New(pool), Names: ingestSvc, Messages: archiveSvc, Jobs: jobsSvc, Exports: exportSvc, Objects: store,
			Done: streamsDone, TrustedProxies: cfg.TrustedProxies, Log: log,
		})),
		ReadHeaderTimeout: 10 * time.Second,
	}
	srv.RegisterOnShutdown(func() {
		close(streamsDone)
		waManager.CancelPairing()
	})

	errCh := make(chan error, 1)
	go func() {
		log.Info("http server listening", "addr", cfg.HTTPAddr)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
	}

	shutdown(log, cfg.ShutdownTimeout, srv, bgCancel, jobQueue, waManager.Close)
	log.Info("stopped")
	return nil
}

// shutdown stops the server in this order, inside one time budget:
//
//  1. Stop accepting HTTP requests and end the streams. Running requests may
//     finish (at most half of the budget).
//  2. Stop the periodic loops and the queue workers. Running tasks may finish.
//     When the budget ends, they are interrupted and go back to the queue.
//  3. Disconnect the WhatsApp clients.
//
// The caller closes the database after it returns (deferred calls).
func shutdown(log *slog.Logger, timeout time.Duration, srv *http.Server, stopLoops context.CancelFunc, q *queue.Queue, closeWA func()) {
	budget, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	log.Info("shutting down", "timeout", timeout)

	httpCtx, httpCancel := context.WithTimeout(budget, timeout/2)
	if err := srv.Shutdown(httpCtx); err != nil {
		log.Warn("http requests did not finish in time, closing them", "error", err)
		_ = srv.Close()
	}
	httpCancel()

	stopLoops()
	if err := q.Shutdown(budget); err != nil {
		log.Warn("queue stopped with interrupted tasks", "error", err)
	}

	closeWA()
}
