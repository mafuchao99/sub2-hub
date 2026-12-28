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
		&model.SVGPrompt{},
		&model.SVGPromptConfig{},
		&model.VisionJudgeConfig{},
	); err != nil {
		return nil, fmt.Errorf("auto migrate: %w", err)
	}

	if err := SeedDefaultSVGPrompts(gdb); err != nil {
		return nil, fmt.Errorf("seed default svg prompts: %w", err)
	}

	return gdb, nil
}

// DefaultSVGPromptSeeds holds the built-in starter SVG prompts seeded once on first initialization.
// Admins can freely disable, edit, or delete any of them and they will not be re-created on restart.
var DefaultSVGPromptSeeds = []struct {
	Title   string
	Content string
}{
	{Title: "骑自行车的鹈鹕", Content: "用 SVG 画一只正在骑自行车的鹈鹕。"},
	{Title: "骑自行车的企鹅", Content: "用 SVG 画一只正在骑自行车的企鹅。"},
	{Title: "骑自行车的浣熊", Content: "用 SVG 画一只正在骑自行车的浣熊。"},
	{Title: "玩滑板的猫", Content: "用 SVG 画一只正在玩滑板的猫。"},
	{Title: "玩滑板的乌龟", Content: "用 SVG 画一只正在玩滑板的乌龟。"},
	{Title: "骑电动滑板车的火烈鸟", Content: "用 SVG 画一只正在骑电动滑板车的火烈鸟。"},
	{Title: "骑自行车的鸵鸟", Content: "用 SVG 画一只正在骑自行车的鸵鸟。"},
	{Title: "骑迷你自行车的大象", Content: "用 SVG 画一头正在骑迷你自行车的大象。"},
	{Title: "驾驶卡丁车的袋鼠", Content: "用 SVG 画一只正在驾驶卡丁车的袋鼠。"},
	{Title: "驾驶拖拉机的猴子", Content: "用 SVG 画一只正在驾驶拖拉机的猴子。"},
}

func SeedDefaultSVGPrompts(gdb *gorm.DB) error {
	var cfgCount int64
	if err := gdb.Model(&model.SVGPromptConfig{}).Count(&cfgCount).Error; err != nil {
		return err
	}
	if cfgCount > 0 {
		return nil
	}
	return gdb.Transaction(func(tx *gorm.DB) error {
		var existing int64
		if err := tx.Model(&model.SVGPromptConfig{}).Count(&existing).Error; err != nil {
			return err
		}
		if existing > 0 {
			return nil
		}
		now := time.Now().UTC()
		var promptCount int64
		if err := tx.Model(&model.SVGPrompt{}).Count(&promptCount).Error; err != nil {
			return err
		}
		if promptCount == 0 {
			for i, item := range DefaultSVGPromptSeeds {
				p := model.SVGPrompt{
					Title:     item.Title,
					Content:   item.Content,
					Enabled:   true,
					SortOrder: (i + 1) * 10,
					CreatedAt: now,
					UpdatedAt: now,
				}
				if err := tx.Create(&p).Error; err != nil {
					return err
				}
			}
		}
		cfg := model.SVGPromptConfig{
			SelectionMode:         "random_all",
			SelectedPromptIDsJSON: "[]",
			FixedPromptID:         0,
			SequentialCursor:      0,
			SeededDefaults:        true,
			UpdatedAt:             now,
		}
		return tx.Create(&cfg).Error
	})
}
