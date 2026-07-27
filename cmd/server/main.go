package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/enduro-navigator/enduro-live/internal/live"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	secret := os.Getenv("ROOM_SIGNING_SECRET")
	if len(secret) < 32 {
		logger.Error("ROOM_SIGNING_SECRET must contain at least 32 characters")
		os.Exit(1)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	api, err := live.NewServer(live.Config{
		SigningSecret:  []byte(secret),
		AllowedOrigins: os.Getenv("ALLOWED_ORIGINS"),
		Logger:         logger,
	})
	if err != nil {
		logger.Error("cannot initialize server", "error", err)
		os.Exit(1)
	}

	httpServer := &http.Server{
		Addr:              "0.0.0.0:" + port,
		Handler:           api.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       75 * time.Second,
	}

	go func() {
		logger.Info("enduro live server started", "address", httpServer.Addr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server stopped unexpectedly", "error", err)
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop

	logger.Info("shutting down")
	api.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(ctx); err != nil {
		logger.Error("graceful shutdown failed", "error", err)
	}
}
