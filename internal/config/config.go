package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Config struct {
	HTTPAddr            string
	LogLevel            slog.Level
	DatabaseURL         string
	TelegramBotToken    string
	DBConnectTimeout    time.Duration
	HTTPShutdownTimeout time.Duration
}

func Load() (Config, error) {
	cfg := Config{
		HTTPAddr:         envOrDefault("HTTP_ADDR", ":8080"),
		DatabaseURL:      os.Getenv("DATABASE_URL"),
		TelegramBotToken: os.Getenv("TELEGRAM_BOT_TOKEN"),
	}
	if strings.TrimSpace(cfg.DatabaseURL) == "" {
		return Config{}, errors.New("DATABASE_URL is required")
	}
	if _, err := pgxpool.ParseConfig(cfg.DatabaseURL); err != nil {
		return Config{}, errors.New("DATABASE_URL must be a valid PostgreSQL connection string")
	}
	if valid, _ := regexp.MatchString(`^[1-9][0-9]*:[A-Za-z0-9_-]+$`, cfg.TelegramBotToken); !valid {
		return Config{}, errors.New("TELEGRAM_BOT_TOKEN must contain a valid BotFather token")
	}
	_, port, err := net.SplitHostPort(cfg.HTTPAddr)
	if err != nil {
		return Config{}, errors.New("HTTP_ADDR must have the form host:port or :port")
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 {
		return Config{}, errors.New("HTTP_ADDR port must be between 1 and 65535")
	}
	if err := cfg.LogLevel.UnmarshalText([]byte(envOrDefault("LOG_LEVEL", "info"))); err != nil {
		return Config{}, errors.New("LOG_LEVEL must be a valid slog level")
	}
	cfg.DBConnectTimeout, err = positiveDuration("DB_CONNECT_TIMEOUT", "5s")
	if err != nil {
		return Config{}, err
	}
	cfg.HTTPShutdownTimeout, err = positiveDuration("HTTP_SHUTDOWN_TIMEOUT", "10s")
	if err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func envOrDefault(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}

func positiveDuration(key, fallback string) (time.Duration, error) {
	duration, err := time.ParseDuration(envOrDefault(key, fallback))
	if err != nil || duration <= 0 {
		return 0, fmt.Errorf("%s must be a positive Go duration", key)
	}
	return duration, nil
}
