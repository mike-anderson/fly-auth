package main

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"fly-auth/internal/apikey"
	"fly-auth/internal/app"
	"fly-auth/internal/auth"
	"fly-auth/internal/config"
	"fly-auth/internal/console"
	"fly-auth/internal/files"
	"fly-auth/internal/registry"
	"fly-auth/internal/wakes"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	cfg, err := config.LoadFromEnv()
	if err != nil {
		log.Fatalf("config error: %v", err)
	}

	verifier, err := auth.NewJWTVerifier(cfg.AuthBaseURL, cfg.AuthJWKSURL)
	if err != nil {
		log.Fatalf("auth verifier error: %v", err)
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("database error: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		log.Fatalf("database ping failed: %v", err)
	}

	store, err := registry.NewPGStore(ctx, pool)
	if err != nil {
		log.Fatalf("registry error: %v", err)
	}
	keyStore, err := apikey.NewPGStore(ctx, pool)
	if err != nil {
		log.Fatalf("api key store error: %v", err)
	}

	wakeStore, err := wakes.NewPGStore(ctx, pool)
	if err != nil {
		log.Fatalf("wakes store error: %v", err)
	}
	sprites := registry.NewCachedStore(store, 30*time.Second)
	// SpriteToken authenticates against the Sprites API as well as the
	// upstreams, so the console needs no credential of its own.
	consoleClient := console.NewHTTPClient(cfg.SpritesAPIURL, cfg.SpriteToken)
	fire := wakes.Dispatch(
		wakes.HTTPFire(cfg.SpriteToken, sprites),
		wakes.CommandFire(consoleClient, sprites, cfg.SpriteOrgID, cfg.ConsoleShell, cfg.AdminEmails),
	)
	scheduler := wakes.NewScheduler(wakeStore, fire, wakes.RealClock, slog.Default())
	runCtx, stopScheduler := context.WithCancel(ctx)
	schedulerDone := make(chan struct{})
	go func() { scheduler.Run(runCtx); close(schedulerDone) }()

	handler := app.New(cfg, verifier,
		sprites,
		apikey.NewCachedStore(keyStore, 5*time.Minute),
		consoleClient,
		files.NewHTTPClient(cfg.SpritesAPIURL, cfg.SpriteToken),
		wakeStore, scheduler.Nudge,
	)
	server := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("listening on %s", cfg.Addr())
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server failed: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	<-stop

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		log.Fatalf("shutdown failed: %v", err)
	}
	stopScheduler()
	<-schedulerDone
}
