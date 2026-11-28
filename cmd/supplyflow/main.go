package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"

	"supplyflow/internal/config"
	"supplyflow/internal/httpserver"
	"supplyflow/internal/postgres"
	"supplyflow/internal/postgres/db"
	"supplyflow/internal/telegram"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("service", "supplyflow")
	cfg, err := config.Load()
	if err != nil {
		logger.Error("invalid configuration", "error", err)
		os.Exit(1)
	}
	logger = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: cfg.LogLevel,
	})).With("service", "supplyflow")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg, logger); err != nil {
		logger.Error("application stopped with error", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	pool, err := postgres.Open(ctx, cfg.DatabaseURL, cfg.DBConnectTimeout)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer pool.Close()
	logger.Info("PostgreSQL connected")

	listener, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen HTTP: %w", err)
	}
	server := httpserver.New(cfg.HTTPAddr, logger, db.New(pool).CheckConnection)
	bot := telegram.New(cfg.TelegramBotToken, pool, logger)
	runtimeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopped := make(chan error, 2)
	logger.Info("HTTP server started", "address", listener.Addr().String())
	go func() { stopped <- httpserver.Run(runtimeCtx, server, listener, cfg.HTTPShutdownTimeout) }()
	go func() { stopped <- bot.Run(runtimeCtx) }()
	first := <-stopped
	cancel()
	err = errors.Join(first, <-stopped)
	logger.Info("HTTP server stopped")
	return err
}
