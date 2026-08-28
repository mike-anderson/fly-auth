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
	"fly-auth/internal/registry"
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

	// The browser console is optional: without a Sprites API token the client
	// stays nil and every /console route reports 503.
	var consoleClient console.Client
	if cfg.SpritesAPIToken != "" {
		consoleClient = console.NewHTTPClient(cfg.SpritesAPIURL, cfg.SpritesAPIToken, slog.Default())
	} else {
		log.Printf("console disabled: SPRITES_API_TOKEN is not set")
	}

	handler := app.New(cfg, verifier,
		registry.NewCachedStore(store, 30*time.Second),
		apikey.NewCachedStore(keyStore, 5*time.Minute),
		consoleClient,
	)
	server := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("listening on :%s", cfg.Port)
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
}
