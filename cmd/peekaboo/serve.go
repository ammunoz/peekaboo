package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ammunoz/peekaboo/internal/admin"
	"github.com/ammunoz/peekaboo/internal/agentws"
	"github.com/ammunoz/peekaboo/internal/aggregate"
	"github.com/ammunoz/peekaboo/internal/alerts"
	"github.com/ammunoz/peekaboo/internal/backup"
	"github.com/ammunoz/peekaboo/internal/commands"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/ingest"
	"github.com/ammunoz/peekaboo/internal/ops"
	"github.com/ammunoz/peekaboo/internal/project"
	"github.com/ammunoz/peekaboo/internal/statussock"
	"github.com/ammunoz/peekaboo/internal/store"
	"github.com/ammunoz/peekaboo/web"
)

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if p := strings.TrimSpace(part); p != "" {
			*s = append(*s, p)
		}
	}
	return nil
}

func serveCmd(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		configPath   = fs.String("config", "", "path to peekaboo.toml (defaults if empty)")
		dev          = fs.Bool("dev", false, "enable development mode (loopback admin only)")
		devAuth      stringList
		devLoginFlag = fs.String("dev-login", "", "development login fallback when Tailscale-User-Login is missing (dev mode only)")
		listenAdmin  = fs.String("listen-admin", "", "override [listen].admin")
		dbPath       = fs.String("db", "", "override [db].path")
		noUI         = fs.Bool("no-ui", false, "serve API only (no embedded UI)")
		helperSock   = fs.String("helper-socket", ops.DefaultHelperSocket, "peekaboo-ctl socket path (empty disables the helper)")
		adaptersDir  = fs.String("adapters-dir", ops.DefaultAdaptersDir, "adapter config directory")
	)
	fs.Var(&devAuth, "dev-auth", "development grant: login:role or login:role@game (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cfg := config.Default()
	if *configPath != "" {
		loaded, err := config.Load(*configPath)
		if err != nil {
			fmt.Fprintf(stderr, "peekaboo serve: %v\n", err)
			return 1
		}
		cfg = loaded
	}
	if *dev {
		cfg.Dev = true
	}
	if *listenAdmin != "" {
		cfg.Listen.Admin = *listenAdmin
	}
	if *dbPath != "" {
		cfg.DB.Path = *dbPath
	}
	if cfg.Dev && !config.IsLoopbackAddr(cfg.Listen.Admin) {
		fmt.Fprintln(stderr, "peekaboo serve: dev mode requires a loopback admin listen address")
		return 1
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(stderr, "peekaboo serve: %v\n", err)
		return 1
	}

	logger := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	logger.Info("starting", "version", version)

	allDevGrantStrings := append([]string(nil), cfg.DevCfg.Grants...)
	allDevGrantStrings = append(allDevGrantStrings, devAuth...)
	var devGrants config.Grants
	if len(allDevGrantStrings) > 0 {
		if !cfg.Dev {
			fmt.Fprintln(stderr, "peekaboo serve: --dev-auth / [dev].grants require dev mode")
			return 1
		}
		parsed, err := config.ParseDevGrants(allDevGrantStrings)
		if err != nil {
			fmt.Fprintf(stderr, "peekaboo serve: %v\n", err)
			return 1
		}
		devGrants = parsed
	}
	devLogin := strings.TrimSpace(*devLoginFlag)
	if devLogin != "" && !cfg.Dev {
		fmt.Fprintln(stderr, "peekaboo serve: --dev-login requires dev mode")
		return 1
	}
	grants, err := config.LoadRoles(cfg.RolesFile)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo serve: %v\n", err)
		return 1
	}
	if len(devGrants) > 0 {
		grants = append(grants, devGrants...)
	}

	if dir := filepath.Dir(cfg.DB.Path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			fmt.Fprintf(stderr, "peekaboo serve: create db dir: %v\n", err)
			return 1
		}
	}
	dbLock, err := backup.AcquireLock(cfg.DB.Path)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo serve: %v\n", err)
		return 1
	}
	defer dbLock.Release()
	st, err := store.Open(cfg.DB.Path)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo serve: %v\n", err)
		return 1
	}
	defer st.Close()
	if err := st.BackfillAlertRules(context.Background()); err != nil {
		logger.Error("backfill alert rules", "err", err.Error())
	}

	h := hub.New(
		hub.WithStore(st),
		hub.WithContainerizedGames(func(gameID string) bool {
			return cfg.Games[gameID].Containerized
		}),
	)
	var statusSrv *statussock.Server
	if srv, err := statussock.Listen(cfg.DB.Path, h); err != nil {
		logger.Warn("status socket unavailable", "err", err.Error())
	} else if srv == nil {
		logger.Warn("status socket disabled", "path", statussock.Path(cfg.DB.Path), "reason", "path exists and is not a socket")
	} else {
		statusSrv = srv
		defer statusSrv.Close()
		logger.Info("listening", "listener", "status", "path", statusSrv.Path())
	}
	var cmdMgr *commands.Manager
	agentSrv := agentws.New(agentws.Config{
		Store: st,
		Hub:   h,
		Project: func(ctx context.Context, gameID, serverID string, events []store.Event) error {
			return project.Apply(ctx, st, gameID, serverID, events)
		},
		OnHello: func(gameID, serverID, instanceID string) {
			if cmdMgr == nil {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmdMgr.OnInstance(ctx, gameID, serverID, instanceID)
		},
		OnCommandResult: func(gameID, serverID string, body agentws.CommandResultBody) {
			if cmdMgr == nil {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmdMgr.HandleResult(ctx, gameID, serverID, commands.Result{
				CommandID:    body.CommandID,
				Status:       body.Status,
				Code:         body.Code,
				Message:      body.Message,
				Data:         body.Data,
				FinishedAtMS: body.FinishedAtMS,
			})
		},
	})
	cmdMgr = commands.New(commands.Config{
		Store:     st,
		Hub:       h,
		Transport: commandTransport{srv: agentSrv},
	})
	cmdMgr.Start()
	defer cmdMgr.Close()
	aggCtx, aggCancel := context.WithCancel(ctx)
	defer aggCancel()
	aggWorker := &aggregate.Worker{
		Store:               st,
		Interval:            60 * time.Second,
		RawDays:             cfg.Retention.RawDays,
		FeedbackDays:        cfg.Retention.FeedbackDays,
		InstallInactiveDays: cfg.Retention.InstallDays,
		OnError:             func(err error) { logger.Error("aggregate tick", "err", err.Error()) },
	}
	go aggWorker.Run(aggCtx)
	alertCtx, alertCancel := context.WithCancel(ctx)
	defer alertCancel()
	// Subscribe the webhook before the evaluator can publish its first tick.
	if webhookURL, err := cfg.Alerts.ResolveWebhookURL(); err != nil {
		fmt.Fprintf(stderr, "peekaboo serve: %v\n", err)
		return 1
	} else if webhookURL != "" {
		wh, err := alerts.NewWebhook(alerts.WebhookConfig{URL: webhookURL, Hub: h, Logger: logger, AllowHTTP: cfg.Dev})
		if err != nil {
			fmt.Fprintf(stderr, "peekaboo serve: %v\n", err)
			return 1
		}
		wh.Start(alertCtx)
		defer wh.Close()
		logger.Info("alert webhook enabled")
	}
	alertDone := make(chan struct{})
	evaluator := alerts.New(alerts.Config{Store: st, Hub: h, Interval: 10 * time.Second, Logger: logger})
	go func() {
		defer close(alertDone)
		evaluator.Run(alertCtx)
	}()
	defer func() {
		alertCancel()
		<-alertDone
	}()
	opsMgr := ops.New(ops.Config{
		Store:       st,
		Hub:         h,
		SocketPath:  *helperSock,
		AdaptersDir: *adaptersDir,
	})
	adminOpts := admin.Config{
		Store:             st,
		Hub:               h,
		TailscaleHost:     cfg.TailscaleHost,
		TailscaleProtocol: cfg.TailscaleProtocol,
		Dev:               cfg.Dev,
		DevLogin:          devLogin,
		Grants:            grants,
		Logger:            logger,
		RawDays:           cfg.Retention.RawDays,
		Commands:          cmdMgr,
		Ops:               opsMgr,
	}
	if !*noUI {
		adminOpts.UI = web.FS()
	} else {
		adminOpts.UI = emptyFS{}
	}
	adminSrv := admin.New(adminOpts)
	defer adminSrv.Close()

	adminLn, err := net.Listen("tcp", cfg.Listen.Admin)
	if err != nil {
		fmt.Fprintf(stderr, "peekaboo serve: listen admin %s: %v\n", cfg.Listen.Admin, err)
		return 1
	}
	agentLn, err := net.Listen("tcp", cfg.Listen.Agent)
	if err != nil {
		adminLn.Close()
		fmt.Fprintf(stderr, "peekaboo serve: listen agent %s: %v\n", cfg.Listen.Agent, err)
		return 1
	}
	ingestLn, err := net.Listen("tcp", cfg.Listen.Ingest)
	if err != nil {
		adminLn.Close()
		agentLn.Close()
		fmt.Fprintf(stderr, "peekaboo serve: listen ingest %s: %v\n", cfg.Listen.Ingest, err)
		return 1
	}

	webOrigins := make(map[string][]string, len(cfg.Games))
	for gameID, g := range cfg.Games {
		webOrigins[gameID] = g.WebOrigins
	}
	ingestSrv := ingest.New(ingest.Config{
		Store:      st,
		WebOrigins: webOrigins,
		Logger:     logger,
		OnFeedback: func(gameID, serverID string) {
			h.Publish(hub.Event{Type: "feedback", GameID: gameID, ServerID: serverID})
		},
	})
	ingestHandler := ingestSrv.Handler()
	servers := []*http.Server{
		{Handler: adminSrv, ReadHeaderTimeout: 10 * time.Second},
		{Handler: agentSrv.Handler(), ReadHeaderTimeout: 10 * time.Second},
		{Handler: ingestHandler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second},
	}
	listeners := []net.Listener{adminLn, agentLn, ingestLn}
	names := []string{"admin", "agent", "ingest"}
	for i := range servers {
		logger.Info("listening", "listener", names[i], "addr", listeners[i].Addr().String(), "dev", cfg.Dev)
	}

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, len(servers))
	for i := range servers {
		go func(srv *http.Server, ln net.Listener) {
			err := srv.Serve(ln)
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
				return
			}
			errCh <- nil
		}(servers[i], listeners[i])
	}

	exitCode := 0
	select {
	case <-sigCtx.Done():
		logger.Info("shutdown", "reason", "signal")
	case err := <-errCh:
		if err != nil {
			logger.Error("listener failed", "err", err.Error())
			exitCode = 1
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := range servers {
		if err := servers[i].Shutdown(shutdownCtx); err != nil {
			_ = servers[i].Close()
		}
	}
	adminSrv.Close()
	aggCancel()
	if statusSrv != nil {
		if err := statusSrv.Close(); err != nil {
			logger.Error("close status socket", "err", err.Error())
			exitCode = 1
		}
	}
	if err := st.Close(); err != nil {
		logger.Error("close store", "err", err.Error())
		exitCode = 1
	}
	return exitCode
}

// emptyFS is an fs.FS with no files, used by --no-ui.
type emptyFS struct{}

func (emptyFS) Open(name string) (fs.File, error) {
	return nil, fs.ErrNotExist
}
