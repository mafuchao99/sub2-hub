package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	devAdminToken    = "sub2-hub-dev-admin-token"
	devEmbedSecret   = "sub2-hub-dev-embed-secret"
	devEncryptionKey = "sub2-hub-dev-encryption-key-change-me"
)

type Config struct {
	Port                      string
	DatabaseDSN               string
	DatabaseDriver            string // "postgres" or "sqlite"
	AdminToken                string
	EmbedSecret               string
	EncryptionKey             string
	RequireEmbedToken         bool
	AllowedFrameAncestors     string
	CORSAllowedOrigins        []string
	ResvgBinary               string
	Timezone                  string
	Location                  *time.Location
	WorkerConcurrency         int
	ProbeTimeout              time.Duration
	ProbeStartGap             time.Duration
	GroupSpreadWindow         time.Duration
	HostConcurrency           int
	ProxyConcurrency          int
	VisionJudgeConcurrency    int
	VisionJudgeStartGap       time.Duration
	ManualProbeQueueLimit     int
	RetentionDays             int
	DevMode                   bool
	AllowInsecureUpstreamHTTP bool
	AllowInternalGatewayProbe bool
}

func Load() (*Config, error) {
	tz := envOrDefault("TZ", "Asia/Shanghai")
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("invalid TZ %q: %w", tz, err)
	}

	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	driver := strings.ToLower(strings.TrimSpace(os.Getenv("DATABASE_DRIVER")))
	if driver == "" {
		if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") || strings.Contains(dsn, "host=") {
			driver = "postgres"
		} else {
			driver = "sqlite"
		}
	}
	switch driver {
	case "postgres", "sqlite":
	default:
		return nil, fmt.Errorf("unsupported DATABASE_DRIVER %q (expected postgres or sqlite)", driver)
	}
	if driver == "postgres" && dsn == "" {
		return nil, errors.New("DATABASE_URL is required when DATABASE_DRIVER=postgres")
	}
	if driver == "sqlite" && dsn == "" {
		dsn = "./data/sub2_hub.db"
	}

	devMode, err := envBoolStrict("DEV_MODE", false)
	if err != nil {
		return nil, err
	}
	requireEmbedToken, err := envBoolStrict("REQUIRE_EMBED_TOKEN", false)
	if err != nil {
		return nil, err
	}
	allowInsecureHTTP, err := envBoolStrict("ALLOW_INSECURE_UPSTREAM_HTTP", devMode)
	if err != nil {
		return nil, err
	}
	allowInternalGateway, err := envBoolStrict("ALLOW_INTERNAL_GATEWAY_PROBE", false)
	if err != nil {
		return nil, err
	}

	// R1-B03: Always validate PostgreSQL DSN using pgx's own parser in ALL modes (including DEV_MODE)
	// so sub2-hub can NEVER accidentally run AutoMigrate or ALTER TABLE against sub2api's business DB.
	if driver == "postgres" {
		if err := validateOwnPostgresDSN(dsn); err != nil {
			return nil, err
		}
	}

	adminToken := strings.TrimSpace(os.Getenv("ADMIN_TOKEN"))
	embedSecret := strings.TrimSpace(os.Getenv("EMBED_SECRET"))
	encKey := strings.TrimSpace(os.Getenv("ENCRYPTION_KEY"))

	if devMode {
		if adminToken == "" {
			adminToken = devAdminToken
		}
		if embedSecret == "" {
			embedSecret = devEmbedSecret
		}
		if encKey == "" {
			encKey = devEncryptionKey
		}
	} else {
		if err := validateProdSecret("ADMIN_TOKEN", adminToken, devAdminToken); err != nil {
			return nil, err
		}
		if err := validateProdSecret("EMBED_SECRET", embedSecret, devEmbedSecret); err != nil {
			return nil, err
		}
		if err := validateProdSecret("ENCRYPTION_KEY", encKey, devEncryptionKey); err != nil {
			return nil, err
		}
	}

	workerConcurrency := clampInt(envInt("PROBE_WORKERS", 4), 1, 16)
	timeoutSec := clampInt(envInt("PROBE_TIMEOUT_SECONDS", 240), 15, 360)
	startGapMs := clampInt(envInt("PROBE_START_GAP_MS", 1000), 0, 10000)
	groupSpreadSec := clampInt(envInt("PROBE_GROUP_SPREAD_SECONDS", 60), 0, 300)
	hostConcurrency := clampInt(envInt("PROBE_HOST_CONCURRENCY", 2), 0, 16)
	proxyConcurrency := clampInt(envInt("PROBE_PROXY_CONCURRENCY", 2), 0, 16)
	judgeConcurrency := clampInt(envInt("VISION_JUDGE_CONCURRENCY", 2), 1, 8)
	judgeStartGapMs := clampInt(envInt("VISION_JUDGE_START_GAP_MS", 1000), 0, 10000)
	manualQueueLimit := clampInt(envInt("MANUAL_PROBE_QUEUE_LIMIT", 16), 1, 64)

	retentionDays := envInt("RETENTION_DAYS", 30)
	if retentionDays < 1 {
		retentionDays = 30
	}

	corsRaw := envOrDefault("CORS_ALLOWED_ORIGINS", "")
	var corsOrigins []string
	for _, item := range strings.Split(corsRaw, ",") {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			corsOrigins = append(corsOrigins, trimmed)
		}
	}

	return &Config{
		Port:                      envOrDefault("PORT", "8090"),
		DatabaseDSN:               dsn,
		DatabaseDriver:            driver,
		AdminToken:                adminToken,
		EmbedSecret:               embedSecret,
		EncryptionKey:             encKey,
		RequireEmbedToken:         requireEmbedToken,
		AllowedFrameAncestors:     envOrDefault("FRAME_ANCESTORS", "'self'"),
		CORSAllowedOrigins:        corsOrigins,
		ResvgBinary:               envOrDefault("RESVG_BIN", "resvg"),
		Timezone:                  tz,
		Location:                  loc,
		WorkerConcurrency:         workerConcurrency,
		ProbeTimeout:              time.Duration(timeoutSec) * time.Second,
		ProbeStartGap:             time.Duration(startGapMs) * time.Millisecond,
		GroupSpreadWindow:         time.Duration(groupSpreadSec) * time.Second,
		HostConcurrency:           hostConcurrency,
		ProxyConcurrency:          proxyConcurrency,
		VisionJudgeConcurrency:    judgeConcurrency,
		VisionJudgeStartGap:       time.Duration(judgeStartGapMs) * time.Millisecond,
		ManualProbeQueueLimit:     manualQueueLimit,
		RetentionDays:             retentionDays,
		DevMode:                   devMode,
		AllowInsecureUpstreamHTTP: allowInsecureHTTP,
		AllowInternalGatewayProbe: allowInternalGateway,
	}, nil
}

func validateProdSecret(name, val, devDefault string) error {
	if val == "" {
		return fmt.Errorf("%s is required in production (or set DEV_MODE=true for local dev)", name)
	}
	if val == devDefault || strings.Contains(strings.ToUpper(val), "CHANGE_ME") {
		return fmt.Errorf("%s must not use dev default or CHANGE_ME placeholder in production", name)
	}
	if len(val) < 16 {
		return errors.New(name + " must be at least 16 characters in production")
	}
	return nil
}

func (c *Config) ListenAddr() string {
	if strings.HasPrefix(c.Port, ":") {
		return c.Port
	}
	return fmt.Sprintf(":%s", c.Port)
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return v
}

func clampInt(v, minVal, maxVal int) int {
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}

func envBoolStrict(key string, fallback bool) (bool, error) {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if raw == "" {
		return fallback, nil
	}
	switch raw {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("invalid boolean value %q for %s (expected true/false/1/0/yes/no)", raw, key)
	}
}

// validateOwnPostgresDSN parses DATABASE_URL with pgx.ParseConfig (the exact driver parser)
// and rejects unparseable DSNs or any primary/fallback host/dbname pointing to sub2api (R1-B03).
func validateOwnPostgresDSN(dsn string) error {
	trimmed := strings.TrimSpace(dsn)
	if trimmed == "" {
		return errors.New("DATABASE_URL is empty")
	}
	parsed, err := pgx.ParseConfig(trimmed)
	if err != nil {
		// Never include raw DSN in error output.
		return errors.New("invalid PostgreSQL DATABASE_URL format")
	}
	if strings.EqualFold(strings.TrimSpace(parsed.Database), "sub2api") ||
		strings.EqualFold(strings.TrimSpace(parsed.Host), "sub2api-postgres") {
		return errors.New("DATABASE_URL points to the sub2api business database; sub2-hub must use its own dedicated database (e.g. sub2_hub)")
	}
	for _, fb := range parsed.Fallbacks {
		if strings.EqualFold(strings.TrimSpace(fb.Host), "sub2api-postgres") {
			return errors.New("DATABASE_URL fallback host points to sub2api-postgres; refusing to use business database")
		}
	}
	return nil
}
