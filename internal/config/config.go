package config

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Config is the complete runtime configuration. It is loaded once at startup
// and treated as immutable afterwards.
type Config struct {
	Addr string

	DatabaseURL string
	JWTSecret   string

	StorageRoot string
	PublicURL   string
	TrustProxy  bool

	AccessTokenTTL  time.Duration
	RefreshTokenTTL time.Duration
	MaxUploadBytes  int64
	DefaultQuota    int64
	TrashRetention  time.Duration
	JanitorInterval time.Duration
	ShutdownTimeout time.Duration

	LogLevel  slog.Level
	LogFormat string // "json" or "text"
}

// Load reads configuration from the environment, optionally seeding missing
// variables from .env. Real environment variables always win.
func Load() (Config, error) {
	if err := godotenv.Load(); err != nil && !os.IsNotExist(err) {
		return Config{}, fmt.Errorf("load .env: %w", err)
	}

	cfg := Config{
		Addr:        env("APP_ADDR", ":8080"),
		DatabaseURL: os.Getenv("DATABASE_URL"),
		JWTSecret:   os.Getenv("JWT_SECRET"),
		StorageRoot: env("STORAGE_ROOT", "./data"),
		PublicURL:   strings.TrimRight(env("PUBLIC_BASE_URL", "http://localhost:8080"), "/"),
		LogFormat:   env("LOG_FORMAT", "json"),
	}

	var err error
	if cfg.TrustProxy, err = envBool("TRUST_PROXY", false); err != nil {
		return Config{}, err
	}
	if cfg.AccessTokenTTL, err = envDuration("ACCESS_TOKEN_TTL", 15*time.Minute); err != nil {
		return Config{}, err
	}
	if cfg.RefreshTokenTTL, err = envDuration("REFRESH_TOKEN_TTL", 30*24*time.Hour); err != nil {
		return Config{}, err
	}
	if cfg.MaxUploadBytes, err = envBytes("MAX_UPLOAD_BYTES", 1<<30); err != nil {
		return Config{}, err
	}
	if cfg.DefaultQuota, err = envBytes("DEFAULT_QUOTA_BYTES", 5<<30); err != nil {
		return Config{}, err
	}
	if cfg.TrashRetention, err = envDuration("TRASH_RETENTION", 7*24*time.Hour); err != nil {
		return Config{}, err
	}
	if cfg.JanitorInterval, err = envDuration("JANITOR_INTERVAL", 15*time.Minute); err != nil {
		return Config{}, err
	}
	if cfg.ShutdownTimeout, err = envDuration("SHUTDOWN_TIMEOUT", 15*time.Second); err != nil {
		return Config{}, err
	}

	level := env("LOG_LEVEL", "info")
	if err := cfg.LogLevel.UnmarshalText([]byte(level)); err != nil {
		return Config{}, fmt.Errorf("invalid LOG_LEVEL %q: %w", level, err)
	}
	if cfg.LogFormat != "json" && cfg.LogFormat != "text" {
		return Config{}, fmt.Errorf("invalid LOG_FORMAT %q: want json or text", cfg.LogFormat)
	}

	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) validate() error {
	if c.DatabaseURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	if c.JWTSecret != "" && len(c.JWTSecret) < 32 {
		return fmt.Errorf("JWT_SECRET must be at least 32 bytes")
	}
	if c.StorageRoot == "" {
		return fmt.Errorf("STORAGE_ROOT must not be empty")
	}
	if c.MaxUploadBytes <= 0 {
		return fmt.Errorf("MAX_UPLOAD_BYTES must be positive")
	}
	if c.DefaultQuota <= 0 {
		return fmt.Errorf("DEFAULT_QUOTA_BYTES must be positive")
	}
	if c.AccessTokenTTL <= 0 || c.RefreshTokenTTL <= 0 {
		return fmt.Errorf("token TTLs must be positive")
	}
	if c.TrashRetention <= 0 || c.JanitorInterval <= 0 || c.ShutdownTimeout <= 0 {
		return fmt.Errorf("retention, janitor and shutdown durations must be positive")
	}
	return nil
}

func env(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

func envBool(key string, fallback bool) (bool, error) {
	raw, ok := os.LookupEnv(key)
	if !ok || raw == "" {
		return fallback, nil
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("invalid %s %q: %w", key, raw, err)
	}
	return v, nil
}

func envDuration(key string, fallback time.Duration) (time.Duration, error) {
	raw, ok := os.LookupEnv(key)
	if !ok || raw == "" {
		return fallback, nil
	}
	v, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: %w", key, raw, err)
	}
	return v, nil
}

func envBytes(key string, fallback int64) (int64, error) {
	raw, ok := os.LookupEnv(key)
	if !ok || raw == "" {
		return fallback, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("invalid %s %q: want a non-negative byte count", key, raw)
	}
	return v, nil
}
