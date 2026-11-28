package config

import (
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	setEnvironment(t)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPAddr != ":8080" || cfg.LogLevel != slog.LevelInfo {
		t.Fatalf("unexpected HTTP or logging defaults: %s, %s", cfg.HTTPAddr, cfg.LogLevel)
	}
	if cfg.DBConnectTimeout != 5*time.Second || cfg.HTTPShutdownTimeout != 10*time.Second {
		t.Fatal("unexpected timeout defaults")
	}
}

func TestLoadOverrides(t *testing.T) {
	setEnvironment(t)
	t.Setenv("HTTP_ADDR", "127.0.0.1:9090")
	t.Setenv("LOG_LEVEL", "debug")
	t.Setenv("DB_CONNECT_TIMEOUT", "3s")
	t.Setenv("HTTP_SHUTDOWN_TIMEOUT", "7s")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPAddr != "127.0.0.1:9090" || cfg.LogLevel != slog.LevelDebug {
		t.Fatal("HTTP or logging override not applied")
	}
	if cfg.DBConnectTimeout != 3*time.Second || cfg.HTTPShutdownTimeout != 7*time.Second {
		t.Fatal("timeout override not applied")
	}
}

func TestLoadRejectsInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name  string
		key   string
		value string
	}{
		{name: "missing database", key: "DATABASE_URL", value: ""},
		{name: "missing bot token", key: "TELEGRAM_BOT_TOKEN", value: ""},
		{name: "invalid bot token", key: "TELEGRAM_BOT_TOKEN", value: "123:do-not-log/path"},
		{name: "malformed database", key: "DATABASE_URL", value: "postgres://user:do-not-log@localhost:bad/db"},
		{name: "missing address", key: "HTTP_ADDR", value: ""},
		{name: "missing port", key: "HTTP_ADDR", value: "localhost"},
		{name: "named port", key: "HTTP_ADDR", value: ":http"},
		{name: "zero port", key: "HTTP_ADDR", value: ":0"},
		{name: "out of range port", key: "HTTP_ADDR", value: ":65536"},
		{name: "empty log level", key: "LOG_LEVEL", value: ""},
		{name: "invalid log level", key: "LOG_LEVEL", value: "verbose"},
		{name: "empty connect timeout", key: "DB_CONNECT_TIMEOUT", value: ""},
		{name: "invalid connect timeout", key: "DB_CONNECT_TIMEOUT", value: "soon"},
		{name: "zero connect timeout", key: "DB_CONNECT_TIMEOUT", value: "0s"},
		{name: "negative shutdown timeout", key: "HTTP_SHUTDOWN_TIMEOUT", value: "-1s"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setEnvironment(t)
			t.Setenv(tt.key, tt.value)
			_, err := Load()
			if err == nil {
				t.Fatal("expected invalid configuration to fail")
			}
			if !strings.Contains(err.Error(), tt.key) {
				t.Fatalf("error must identify %s: %v", tt.key, err)
			}
			if strings.Contains(err.Error(), "do-not-log") {
				t.Fatal("error disclosed the database password")
			}
		})
	}
}

func setEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://supplyflow:example@localhost:5432/supplyflow?sslmode=disable")
	t.Setenv("TELEGRAM_BOT_TOKEN", "123456:example-token")
	for _, key := range []string{"HTTP_ADDR", "LOG_LEVEL", "DB_CONNECT_TIMEOUT", "HTTP_SHUTDOWN_TIMEOUT"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
}
