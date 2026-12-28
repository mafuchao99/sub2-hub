package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigStrictValidation(t *testing.T) {
	t.Run("rejects unknown database driver", func(t *testing.T) {
		t.Setenv("DEV_MODE", "true")
		t.Setenv("DATABASE_DRIVER", "mysql")
		_, err := Load()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unsupported DATABASE_DRIVER")
	})

	t.Run("rejects invalid boolean value instead of silent false", func(t *testing.T) {
		t.Setenv("DEV_MODE", "true")
		t.Setenv("REQUIRE_EMBED_TOKEN", "ture")
		_, err := Load()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "REQUIRE_EMBED_TOKEN")
	})

	t.Run("rejects postgres driver without DATABASE_URL", func(t *testing.T) {
		t.Setenv("DEV_MODE", "true")
		t.Setenv("DATABASE_DRIVER", "postgres")
		t.Setenv("DATABASE_URL", "")
		_, err := Load()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "DATABASE_URL is required")
	})

	t.Run("rejects pointing prod DATABASE_URL at sub2api business db", func(t *testing.T) {
		t.Setenv("DEV_MODE", "false")
		t.Setenv("DATABASE_DRIVER", "postgres")
		t.Setenv("DATABASE_URL", "postgres://sub2_hub_app:StrongPwd12345678@sub2api-postgres:5432/sub2api?sslmode=disable")
		t.Setenv("ADMIN_TOKEN", "prod-admin-token-1234567890")
		t.Setenv("EMBED_SECRET", "prod-embed-secret-1234567890")
		t.Setenv("ENCRYPTION_KEY", "prod-encrypt-key-1234567890123456")
		_, err := Load()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "sub2api business database")
	})

	t.Run("rejects sub2api db in DEV_MODE and quoted KV or fallback host DSNs (R1-B03)", func(t *testing.T) {
		cases := []string{
			"host=postgres dbname='sub2api' user=postgres password=secret",
			"postgres://u:p@postgres:5432,sub2api-postgres:5432/sub2_hub?sslmode=disable",
			"postgres://[::1:bad",
		}
		for _, dsn := range cases {
			t.Setenv("DEV_MODE", "true")
			t.Setenv("DATABASE_DRIVER", "postgres")
			t.Setenv("DATABASE_URL", dsn)
			_, err := Load()
			require.Error(t, err, "dsn should be rejected: %s", dsn)
			assert.NotContains(t, err.Error(), "secret", "error must never echo DSN password")
		}
	})

	t.Run("loads new anti-thundering-herd pacing defaults", func(t *testing.T) {
		t.Setenv("DEV_MODE", "true")
		t.Setenv("DATABASE_DRIVER", "sqlite")
		t.Setenv("DATABASE_URL", ":memory:")
		cfg, err := Load()
		require.NoError(t, err)
		assert.Equal(t, 4, cfg.WorkerConcurrency)
		assert.Equal(t, 2, cfg.HostConcurrency)
		assert.Equal(t, 2, cfg.ProxyConcurrency)
		assert.Equal(t, 2, cfg.VisionJudgeConcurrency)
		assert.Equal(t, 16, cfg.ManualProbeQueueLimit)
	})
}
