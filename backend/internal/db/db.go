package db

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"sub2-hub/internal/config"
	"sub2-hub/internal/model"
)

func Open(cfg *config.Config) (*gorm.DB, error) {
	gormCfg := &gorm.Config{
		Logger: logger.Default.LogMode(logger.Warn),
		NowFunc: func() time.Time {
			return time.Now().UTC()
		},
	}

	var (
		gdb *gorm.DB
		err error
	)

	switch cfg.DatabaseDriver {
	case "postgres":
		gdb, err = gorm.Open(postgres.Open(cfg.DatabaseDSN), gormCfg)
		if err != nil {
			return nil, fmt.Errorf("open postgres: %w", err)
		}
		sqlDB, err := gdb.DB()
		if err != nil {
			return nil, err
		}
		sqlDB.SetMaxOpenConns(16)
		sqlDB.SetMaxIdleConns(4)
		sqlDB.SetConnMaxLifetime(30 * time.Minute)
	default:
		if cfg.DatabaseDSN != ":memory:" {
			dir := filepath.Dir(cfg.DatabaseDSN)
			if dir != "" && dir != "." {
				if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
					return nil, fmt.Errorf("create sqlite dir: %w", mkErr)
				}
			}
		}
		gdb, err = gorm.Open(sqlite.Open(cfg.DatabaseDSN), gormCfg)
		if err != nil {
			return nil, fmt.Errorf("open sqlite: %w", err)
		}
		sqlDB, err := gdb.DB()
		if err != nil {
			return nil, err
		}
		// SQLite works best with a single writer connection and WAL mode.
		sqlDB.SetMaxOpenConns(1)
		gdb.Exec("PRAGMA journal_mode=WAL;")
		gdb.Exec("PRAGMA busy_timeout=5000;")
	}

	if err := gdb.AutoMigrate(
		&model.Sub2Source{},
		&model.Sub2GroupPolicy{},
		&model.ChannelConfig{},
		&model.VirtualLine{},
		&model.VirtualLineBinding{},
		&model.ProbeRun{},
		&model.PandaArtwork{},
		&model.ProbeArtifact{},
		&model.VisionJudgeConfig{},
	); err != nil {
		return nil, fmt.Errorf("auto migrate: %w", err)
	}

	return gdb, nil
}
