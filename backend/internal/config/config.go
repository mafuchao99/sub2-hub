package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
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
	if dsn == "" {
		dsn = "./data/sub2_hub.db"
	}

	devMode := envBool("DEV_MODE", false)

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

	workerConcurrency := envInt("PROBE_WORKERS", 4)
	if workerConcurrency < 1 {
		workerConcurrency = 1
	}
	if workerConcurrency > 16 {
		workerConcurrency = 16
	}

	timeoutSec := envInt("PROBE_TIMEOUT_SECONDS", 240)
	if timeoutSec < 15 {
		timeoutSec = 15
	}
	if timeoutSec > 360 {
		timeoutSec = 360
	}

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
		RequireEmbedToken:         envBool("REQUIRE_EMBED_TOKEN", false),
		AllowedFrameAncestors:     envOrDefault("FRAME_ANCESTORS", "'self'"),
		CORSAllowedOrigins:        corsOrigins,
		ResvgBinary:               envOrDefault("RESVG_BIN", "resvg"),
		Timezone:                  tz,
		Location:                  loc,
		WorkerConcurrency:         workerConcurrency,
		ProbeTimeout:              time.Duration(timeoutSec) * time.Second,
		RetentionDays:             retentionDays,
		DevMode:                   devMode,
		AllowInsecureUpstreamHTTP: envBool("ALLOW_INSECURE_UPSTREAM_HTTP", devMode),
		AllowInternalGatewayProbe: envBool("ALLOW_INTERNAL_GATEWAY_PROBE", false),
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

func envBool(key string, fallback bool) bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if raw == "" {
		return fallback
	}
	return raw == "1" || raw == "true" || raw == "yes"
}
