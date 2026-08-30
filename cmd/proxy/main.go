package main

import (
	"context"
	"errors"
	"log"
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

	handler := app.New(cfg, verifier,
		registry.NewCachedStore(store, 30*time.Second),
		apikey.NewCachedStore(keyStore, 5*time.Minute),
		// SpriteToken authenticates against the Sprites API as well as the
		// upstreams, so the console needs no credential of its own.
		console.NewHTTPClient(cfg.SpritesAPIURL, cfg.SpriteToken),
		files.NewHTTPClient(cfg.SpritesAPIURL, cfg.SpriteToken),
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
}
