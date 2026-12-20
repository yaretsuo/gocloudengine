package config

import (
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
	"github.com/yaretsuo/gocloudengine/internal/database"
	"github.com/yaretsuo/gocloudengine/internal/files"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

// Config is the complete runtime configuration. It is loaded once at startup
// and treated as immutable afterwards.
type Config struct {
	Resources                                             resource.Limits
	UploadRechecks                                        []time.Duration
	UploadTombstoneRetention                              string
	UploadEnabled                                         bool
	UploadPolicy                                          upload.Policy
	UploadSessions                                        upload.SessionPolicy
	UploadJournalMaxBytes                                 int64
	UploadReconcile                                       maintenance.UploadReconcilePolicy
	UploadMetricsInterval                                 time.Duration
	UploadIngressIdle, UploadIngressHard, StopGracePeriod time.Duration
	Addr                                                  string
	UnixSocket                                            string
	ProxyUID                                              uint32

	DatabaseURL string
	JWTSecret   string
	DBMaxOpen   int
	DBMaxIdle   int

	StorageRoot      string
	PublicURL        string
	TrustProxy       bool
	TrustedProxies   []netip.Prefix
	Production       bool
	OCI              bool
	Bootstrap        BootstrapConfig
	SetupTokenHash   string
	MetricsEnabled   bool
	ArgonHeapReclaim bool

	AccessTokenTTL      time.Duration
	RefreshTokenTTL     time.Duration
	RefreshFamilyMaxAge time.Duration
	MaxUploadBytes      int64
	DefaultQuota        int64
	TrashRetention      time.Duration
	AuditRetention      time.Duration
	JanitorInterval     time.Duration
	ShutdownTimeout     time.Duration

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
		UnixSocket:  os.Getenv("APP_UNIX_SOCKET"),
		DatabaseURL: os.Getenv("DATABASE_URL"),
		JWTSecret:   os.Getenv("JWT_SECRET"),
		StorageRoot: env("STORAGE_ROOT", "./data"),
		PublicURL:   strings.TrimRight(env("PUBLIC_BASE_URL", "http://localhost:8080"), "/"),
		LogFormat:   env("LOG_FORMAT", "json"),
	}

	var err error
	cfg.Resources = resource.Defaults()
	for key, dst := range map[string]*int64{
		"UPLOAD_STAGING_MAX_BYTES": &cfg.Resources.StagingBytes, "STORAGE_MIN_FREE_BYTES": &cfg.Resources.MinFreeBytes, "STORAGE_MIN_FREE_INODES": &cfg.Resources.MinFreeInodes,
		"MAX_FILES_PER_USER": &cfg.Resources.Files, "MAX_FOLDERS_PER_USER": &cfg.Resources.Folders, "MAX_SHARES_PER_USER": &cfg.Resources.Shares,
	} {
		if *dst, err = envBytes(key, *dst); err != nil {
			return Config{}, err
		}
	}
	for key, dst := range map[string]*int{"UPLOAD_MAX_CONCURRENT": &cfg.Resources.Uploads, "UPLOAD_MAX_CONCURRENT_PER_USER": &cfg.Resources.UploadsPerUser, "ARGON2_MAX_CONCURRENT": &cfg.Resources.ArgonSlots, "ARGON2_QUEUE_SIZE": &cfg.Resources.ArgonQueue} {
		if raw := os.Getenv(key); raw != "" {
			n, e := strconv.Atoi(raw)
			if e != nil {
				return Config{}, fmt.Errorf("invalid %s", key)
			}
			*dst = n
		}
	}
	if cfg.DatabaseURL, err = secret("DATABASE_URL"); err != nil {
		return Config{}, err
	}
	if cfg.DBMaxOpen, err = strconv.Atoi(env("DB_MAX_OPEN_CONNS", strconv.Itoa(database.DefaultMaxOpenConns))); err != nil || cfg.DBMaxOpen < 2 {
		return Config{}, fmt.Errorf("DB_MAX_OPEN_CONNS must be an integer >= 2 (one connection may be pinned by the reconciler)")
	}
	idleDefault := min(cfg.DBMaxOpen, database.DefaultMaxIdleConns)
	if cfg.DBMaxIdle, err = strconv.Atoi(env("DB_MAX_IDLE_CONNS", strconv.Itoa(idleDefault))); err != nil || cfg.DBMaxIdle < 0 || cfg.DBMaxIdle > cfg.DBMaxOpen {
		return Config{}, fmt.Errorf("DB_MAX_IDLE_CONNS must be between 0 and DB_MAX_OPEN_CONNS")
	}
	if cfg.JWTSecret, err = secret("JWT_SECRET"); err != nil {
		return Config{}, err
	}
	appEnv := env("APP_ENV", "development")
	cfg.OCI = appEnv == "oci"
	cfg.Production = appEnv == "production"
	if cfg.Bootstrap, err = LoadBootstrap(); err != nil {
		return Config{}, err
	}
	if cfg.Bootstrap.Local && (!cfg.OCI || runtime.GOOS != "linux") {
		return Config{}, fmt.Errorf("local bootstrap requires Linux OCI deployment")
	}
	if cfg.OCI {
		cfg.SetupTokenHash, err = secret("SETUP_TOKEN_HASH")
		if err != nil {
			return Config{}, err
		}
	}
	if cfg.TrustedProxies, err = httpx.ParseTrustedProxies(os.Getenv("TRUSTED_PROXY_CIDRS")); err != nil {
		return Config{}, err
	}
	if raw := os.Getenv("TRUSTED_PROXY_UID"); raw != "" {
		uid, err := strconv.ParseUint(raw, 10, 31)
		if err != nil || uid == 0 || int(uid) == os.Geteuid() {
			return Config{}, fmt.Errorf("TRUSTED_PROXY_UID must identify a separate non-root proxy user")
		}
		cfg.ProxyUID = uint32(uid)
	}
	if cfg.MetricsEnabled, err = envBool("METRICS_ENABLED"); err != nil {
		return Config{}, err
	}
	if cfg.ArgonHeapReclaim, err = envBool("ARGON2_RECLAIM_HEAP"); err != nil {
		return Config{}, err
	}
	cfg.UploadTombstoneRetention = env("UPLOAD_TOMBSTONE_RETENTION", "infinite")
	if cfg.UploadTombstoneRetention != "infinite" {
		return Config{}, fmt.Errorf("UPLOAD_TOMBSTONE_RETENTION must be infinite; journal GC is prohibited")
	}
	for _, text := range strings.Split(env("UPLOAD_CLEANUP_RECHECKS", "1m,5m,30m,6h,24h"), ",") {
		d, e := time.ParseDuration(strings.TrimSpace(text))
		if e != nil {
			return Config{}, fmt.Errorf("invalid UPLOAD_CLEANUP_RECHECKS")
		}
		cfg.UploadRechecks = append(cfg.UploadRechecks, d)
	}
	if err := files.ValidateUploadRechecks(cfg.UploadRechecks); err != nil {
		return Config{}, err
	}
	if cfg.UploadEnabled, err = envBool("UPLOAD_ROLLOUT_ENABLED"); err != nil {
		return Config{}, err
	}
	if cfg.UploadPolicy, err = upload.LoadPolicyFromEnv(); err != nil {
		return Config{}, err
	}
	cfg.UploadSessions = upload.DefaultSessionPolicy()
	if cfg.UploadSessions.ChunkBytes, err = envBytes("UPLOAD_CHUNK_BYTES", cfg.UploadSessions.ChunkBytes); err != nil {
		return Config{}, err
	}
	for key, dst := range map[string]*time.Duration{
		"UPLOAD_SESSION_IDLE_TIMEOUT":   &cfg.UploadSessions.IdleTimeout,
		"UPLOAD_SESSION_MAX_AGE":        &cfg.UploadSessions.Lifetime,
		"UPLOAD_SESSION_VERIFY_TIMEOUT": &cfg.UploadSessions.VerifyTimeout,
	} {
		if *dst, err = envDuration(key, *dst); err != nil {
			return Config{}, err
		}
	}
	if cfg.UploadJournalMaxBytes, err = envBytes("UPLOAD_JOURNAL_MAX_BYTES", 0); err != nil {
		return Config{}, err
	}
	if cfg.UploadMetricsInterval, err = envDuration("UPLOAD_METRICS_INTERVAL", 30*time.Second); err != nil {
		return Config{}, err
	}
	for key, dst := range map[string]*time.Duration{"UPLOAD_INGRESS_IDLE_TIMEOUT": &cfg.UploadIngressIdle, "UPLOAD_INGRESS_HARD_TIMEOUT": &cfg.UploadIngressHard, "APP_STOP_GRACE_PERIOD": &cfg.StopGracePeriod} {
		if *dst, err = envDuration(key, 0); err != nil {
			return Config{}, err
		}
	}
	p := &cfg.UploadReconcile
	for key, v := range map[string]*int{"UPLOAD_RECONCILE_BATCH": &p.Batch, "UPLOAD_RECONCILE_CONCURRENCY": &p.Concurrency} {
		fallback := 100
		if key == "UPLOAD_RECONCILE_CONCURRENCY" {
			fallback = 4
		}
		n, e := strconv.Atoi(env(key, strconv.Itoa(fallback)))
		if e != nil {
			return Config{}, fmt.Errorf("invalid %s", key)
		}
		*v = n
	}
	if p.RatePerSecond, err = strconv.ParseFloat(env("UPLOAD_RECONCILE_RATE", "20"), 64); err != nil {
		return Config{}, fmt.Errorf("invalid UPLOAD_RECONCILE_RATE")
	}
	for key, item := range map[string]struct {
		dst *time.Duration
		def time.Duration
	}{
		"UPLOAD_RECONCILE_PASS_TIMEOUT": {&p.PassTimeout, time.Minute}, "UPLOAD_RECONCILE_SQL_TIMEOUT": {&p.SQLTimeout, 5 * time.Second}, "UPLOAD_RECONCILE_IO_TIMEOUT": {&p.IOTimeout, 30 * time.Second}, "UPLOAD_RECONCILE_HEARTBEAT": {&p.Heartbeat, time.Second}, "UPLOAD_RECONCILE_INTERVAL": {&p.Interval, time.Second}, "UPLOAD_RECONCILE_OVERDUE_AFTER": {&p.OverdueAfter, time.Hour},
	} {
		if *item.dst, err = envDuration(key, item.def); err != nil {
			return Config{}, err
		}
	}
	if cfg.TrustProxy, err = envBool("TRUST_PROXY"); err != nil {
		return Config{}, err
	}
	if cfg.AccessTokenTTL, err = envDuration("ACCESS_TOKEN_TTL", 15*time.Minute); err != nil {
		return Config{}, err
	}
	if cfg.RefreshTokenTTL, err = envDuration("REFRESH_TOKEN_TTL", 30*24*time.Hour); err != nil {
		return Config{}, err
	}
	if cfg.RefreshFamilyMaxAge, err = envDuration("REFRESH_FAMILY_MAX_AGE", 30*24*time.Hour); err != nil {
		return Config{}, err
	}
	if cfg.MaxUploadBytes, err = envBytes("MAX_UPLOAD_BYTES", 0); err != nil {
		return Config{}, err
	}
	if cfg.DefaultQuota, err = envBytes("DEFAULT_QUOTA_BYTES", 0); err != nil {
		return Config{}, err
	}
	if cfg.TrashRetention, err = envDuration("TRASH_RETENTION", 7*24*time.Hour); err != nil {
		return Config{}, err
	}
	if cfg.AuditRetention, err = envDuration("AUDIT_RETENTION", maintenance.DefaultAuditRetention); err != nil {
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

	if err := validatePublicURL(cfg.PublicURL, cfg.Production); err != nil {
		return Config{}, err
	}
	if cfg.OCI {
		cfg.Production, err = ociRequiresTLS(cfg.PublicURL, cfg.TrustProxy)
		if err != nil {
			return Config{}, err
		}
	}
	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) validate() error {
	if err := c.Resources.Validate(0); err != nil {
		return err
	}
	if err := c.UploadSessions.Validate(); err != nil {
		return err
	}
	if c.UnixSocket != "" {
		if runtime.GOOS != "linux" || !filepath.IsAbs(c.UnixSocket) || !c.TrustProxy || c.ProxyUID == 0 || len(c.TrustedProxies) != 0 {
			return fmt.Errorf("APP_UNIX_SOCKET requires an absolute Linux socket path, TRUST_PROXY and TRUSTED_PROXY_UID without TRUSTED_PROXY_CIDRS")
		}
	} else if c.ProxyUID != 0 {
		return fmt.Errorf("TRUSTED_PROXY_UID requires APP_UNIX_SOCKET")
	} else if c.TrustProxy && len(c.TrustedProxies) == 0 {
		return fmt.Errorf("TRUST_PROXY requires an explicit TRUSTED_PROXY_CIDRS allowlist")
	}
	if c.OCI {
		if _, err := hex.DecodeString(c.SetupTokenHash); err != nil || len(c.SetupTokenHash) != 64 {
			return fmt.Errorf("OCI deployment requires a SHA-256 setup token digest")
		}
		if c.Bootstrap.Local && c.PublicURL == "http://"+c.Bootstrap.Address {
			return fmt.Errorf("bootstrap port must differ from the application port")
		}
	}
	if c.Production {
		if !c.TrustProxy {
			return fmt.Errorf("production requires explicitly trusted TLS proxies")
		}
		if c.StopGracePeriod <= 0 || c.StopGracePeriod <= c.ShutdownTimeout {
			return fmt.Errorf("production APP_STOP_GRACE_PERIOD must exceed SHUTDOWN_TIMEOUT")
		}
	}
	b, err := c.UploadPolicy.Budgets()
	if err != nil {
		return err
	}
	if c.UploadIngressIdle < 0 || c.UploadIngressHard < 0 || c.StopGracePeriod < 0 {
		return fmt.Errorf("ingress/stop budgets cannot be negative")
	}
	if c.UploadEnabled {
		if c.UploadIngressIdle > 0 && c.UploadIngressIdle < c.UploadPolicy.IdleTimeout {
			return fmt.Errorf("ingress idle timeout is shorter than upload idle policy")
		}
		partRequest, err := c.UploadPolicy.PartRequestBudget()
		if err != nil {
			return err
		}
		if c.UploadIngressHard > 0 && c.UploadIngressHard < max(b.Request, partRequest) {
			return fmt.Errorf("ingress hard timeout is shorter than upload request budget")
		}
		if c.StopGracePeriod > 0 {
			need := []time.Duration{c.ShutdownTimeout, c.UploadPolicy.ResolutionTimeout, max(c.UploadReconcile.IOTimeout, c.UploadReconcile.SQLTimeout), 5 * time.Second}
			left := c.StopGracePeriod
			for _, d := range need {
				if d > left {
					return fmt.Errorf("APP_STOP_GRACE_PERIOD cannot cover upload shutdown/resolution/worker budgets")
				}
				left -= d
			}
		}
	}
	if c.UploadEnabled && c.UploadJournalMaxBytes <= 0 {
		return fmt.Errorf("UPLOAD_JOURNAL_MAX_BYTES must be measured and configured before enabling uploads")
	}
	if c.UploadMetricsInterval <= 0 {
		return fmt.Errorf("UPLOAD_METRICS_INTERVAL must be positive")
	}
	if err := c.UploadReconcile.Validate(); err != nil {
		return err
	}
	if c.DatabaseURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	if c.JWTSecret != "" && len(c.JWTSecret) < 32 {
		return fmt.Errorf("JWT_SECRET must be at least 32 bytes")
	}
	if c.StorageRoot == "" {
		return fmt.Errorf("STORAGE_ROOT must not be empty")
	}
	if c.MaxUploadBytes < 0 {
		return fmt.Errorf("MAX_UPLOAD_BYTES must be nonnegative")
	}
	if c.DefaultQuota < 0 {
		return fmt.Errorf("DEFAULT_QUOTA_BYTES must be nonnegative")
	}
	if c.AccessTokenTTL < time.Second || c.AccessTokenTTL > 24*time.Hour || c.RefreshTokenTTL < time.Second || c.RefreshTokenTTL > 365*24*time.Hour {
		return fmt.Errorf("ACCESS_TOKEN_TTL must be 1s..24h and REFRESH_TOKEN_TTL 1s..8760h")
	}
	if c.RefreshFamilyMaxAge < time.Second || c.RefreshFamilyMaxAge > 365*24*time.Hour {
		return fmt.Errorf("REFRESH_FAMILY_MAX_AGE must be between 1s and 365 days")
	}
	if c.TrashRetention <= 0 || c.JanitorInterval <= 0 || c.ShutdownTimeout <= 0 {
		return fmt.Errorf("retention, janitor and shutdown durations must be positive")
	}
	// The RC3.1 function takes microseconds and multiplies them by an interval
	// using float8. Stay within its exact integer range.
	if c.AuditRetention < time.Microsecond || c.AuditRetention%time.Microsecond != 0 ||
		c.AuditRetention.Microseconds() > 1<<53 {
		return fmt.Errorf("AUDIT_RETENTION must be a positive whole number of microseconds up to 2^53 microseconds")
	}
	return nil
}

// File values take precedence over environment/.env values, including a stale
// development value. Fail closed when a configured secret file cannot be read.
func secret(key string) (string, error) {
	if path := os.Getenv(key + "_FILE"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read %s_FILE: %w", key, err)
		}
		value := strings.TrimSpace(string(data))
		if value == "" {
			return "", fmt.Errorf("%s_FILE is empty", key)
		}
		return value, nil
	}
	return os.Getenv(key), nil
}

func env(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

func envBool(key string) (bool, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return false, nil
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
