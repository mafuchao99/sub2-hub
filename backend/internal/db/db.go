package db

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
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
		Logger: logger.New(
			log.New(os.Stdout, "\r\n", log.LstdFlags),
			logger.Config{
				SlowThreshold:             500 * time.Millisecond,
				LogLevel:                  logger.Warn,
				IgnoreRecordNotFoundError: true,
				ParameterizedQueries:      true,
				Colorful:                  false,
			},
		),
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
		if cfg.DatabaseDSN == "" {
			return nil, fmt.Errorf("open postgres: DATABASE_URL is empty")
		}
		gdb, err = gorm.Open(postgres.Open(cfg.DatabaseDSN), gormCfg)
		if err != nil {
			return nil, fmt.Errorf("open postgres: connection failed (check DATABASE_URL)")
		}
		sqlDB, err := gdb.DB()
		if err != nil {
			return nil, err
		}
		sqlDB.SetMaxOpenConns(16)
		sqlDB.SetMaxIdleConns(4)
		sqlDB.SetConnMaxLifetime(30 * time.Minute)
		// R1-B03: Read-only DB identity verification BEFORE executing any DDL/AutoMigrate.
		if idErr := verifySafeOwnPostgresIdentity(gdb); idErr != nil {
			_ = sqlDB.Close()
			return nil, idErr
		}
	case "", "sqlite":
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
	default:
		return nil, fmt.Errorf("unsupported database driver %q", cfg.DatabaseDriver)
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

	// P0-01: Ensure existing PostgreSQL deployments widen panda_artworks text columns cleanly
	// so prompts up to 2000 chars never fail post-spend persistence with varchar(255) overflow.
	if cfg.DatabaseDriver == "postgres" {
		for _, stmt := range []string{
			"ALTER TABLE panda_artworks ALTER COLUMN scene_title TYPE text",
			"ALTER TABLE panda_artworks ALTER COLUMN scene_subtitle TYPE text",
			"ALTER TABLE panda_artworks ALTER COLUMN required_props TYPE text",
		} {
			if err := gdb.Exec(stmt).Error; err != nil {
				return nil, fmt.Errorf("migrate postgres column (%s): %w", stmt, err)
			}
		}
	}

	if err := SeedDefaultSVGPrompts(gdb); err != nil {
		return nil, fmt.Errorf("seed default svg prompts: %w", err)
	}

	if err := backfillSVGReviewDefaults(gdb); err != nil {
		return nil, fmt.Errorf("backfill svg review defaults: %w", err)
	}

	// R1-H05 / R2-H02: Backfill LastProbedModel on legacy channel rows from their latest ProbeRun,
	// or atomically reset to pending when legacy history disagrees with current policy TargetModel.
	// Fail-closed on DB errors so stale unattributed models never leak into public aggregation.
	if err := backfillLegacyChannelModels(gdb); err != nil {
		return nil, fmt.Errorf("backfill legacy channel models: %w", err)
	}

	return gdb, nil
}

// verifySafeOwnPostgresIdentity executes a single fail-closed read-only metadata check to guarantee
// sub2-hub never runs migrations against sub2api's business database even under aliased hostnames
// or when sub2-hub tables were accidentally created there previously (R1-B03, R2-B02).
func verifySafeOwnPostgresIdentity(gdb *gorm.DB) error {
	var res struct {
		DBName         string
		Sub2TableCount int64
	}
	if err := gdb.Raw(`
		SELECT
			current_database() AS db_name,
			(
				SELECT COUNT(*)
				FROM information_schema.tables
				WHERE table_schema = current_schema()
				  AND table_name IN ('accounts', 'account_groups', 'proxies')
			) AS sub2_table_count
	`).Scan(&res).Error; err != nil {
		return fmt.Errorf("verify postgres database identity failed (fail-closed): %w", err)
	}
	return validatePostgresIdentity(res.DBName, res.Sub2TableCount)
}

func validatePostgresIdentity(dbName string, sub2TableCount int64) error {
	trimmed := strings.TrimSpace(dbName)
	if trimmed == "" {
		return errors.New("verify postgres database identity failed: empty current_database()")
	}
	if strings.EqualFold(trimmed, "sub2api") {
		return fmt.Errorf("refusing to migrate database %q: appears to be sub2api business database", trimmed)
	}
	if sub2TableCount >= 3 {
		return fmt.Errorf("refusing to migrate database %q: detected sub2api business tables (accounts/account_groups/proxies); sub2-hub requires an isolated dedicated database", trimmed)
	}
	return nil
}

func backfillLegacyChannelModels(gdb *gorm.DB) error {
	var legacyChannels []model.ChannelConfig
	if err := gdb.Where("COALESCE(last_probed_model, '') = '' AND last_probed_at IS NOT NULL").Find(&legacyChannels).Error; err != nil {
		return err
	}
	if len(legacyChannels) == 0 {
		return nil
	}
	var policies []model.Sub2GroupPolicy
	if err := gdb.Find(&policies).Error; err != nil {
		return err
	}
	policyModelByKey := make(map[string]string, len(policies))
	for _, p := range policies {
		policyModelByKey[fmt.Sprintf("%d:%d", p.SourceID, p.Sub2GroupID)] = strings.TrimSpace(p.TargetModel)
	}

	return gdb.Transaction(func(tx *gorm.DB) error {
		for _, ch := range legacyChannels {
			var latest model.ProbeRun
			err := tx.Select("requested_model").
				Where("channel_id = ?", ch.ID).
				Order("created_at DESC, id DESC").
				First(&latest).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}

			policyModel := policyModelByKey[fmt.Sprintf("%d:%d", ch.SourceID, ch.Sub2GroupID)]
			latestModel := strings.TrimSpace(latest.RequestedModel)
			if err == nil && latestModel != "" && (policyModel == "" || latestModel == policyModel) {
				if upErr := tx.Model(&model.ChannelConfig{}).Where("id = ?", ch.ID).
					Update("last_probed_model", latestModel).Error; upErr != nil {
					return upErr
				}
				continue
			}

			// Legacy channel has either no verifiable ProbeRun or its historical model differs from the
			// live policy TargetModel -> atomically reset to pending for the current model (R2-H02).
			resetUpdates := map[string]any{
				"last_probed_model":    policyModel,
				"last_probed_at":       nil,
				"last_candy_probed_at": nil,
				"last_panda_probed_at": nil,
			}
			if ch.LastStatus != "skipped" {
				resetUpdates["last_status"] = "pending"
				resetUpdates["last_score"] = 0
				resetUpdates["last_meta_score"] = 0
				resetUpdates["last_logic_score"] = 0
				resetUpdates["last_panda_score"] = 0
				resetUpdates["avg_reasoning_tokens"] = 0
				resetUpdates["avg_ttft_ms"] = 0
				resetUpdates["model_match_rate"] = 0
				resetUpdates["red_flags_json"] = "[]"
			}
			if upErr := tx.Model(&model.ChannelConfig{}).Where("id = ?", ch.ID).
				Updates(resetUpdates).Error; upErr != nil {
				return upErr
			}
		}
		return nil
	})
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
			SelectionMode:            "random_all",
			SelectedPromptIDsJSON:    "[]",
			FixedPromptID:            0,
			SequentialCursor:         0,
			SeededDefaults:           true,
			ReviewEnabled:            true,
			AutoApproveMinTokens:     2000,
			RetryOnLowTokens:         true,
			RetryRequireManualReview: true,
			UpdatedAt:                now,
		}
		return tx.Create(&cfg).Error
	})
}

func backfillSVGReviewDefaults(gdb *gorm.DB) error {
	// L4: Legacy rows created before SVG review introduction are explicitly exempted as auto_approved
	// so upgrades never blank out existing public galleries. Fast-check existence first to avoid full-table writes on every boot.
	checks := []struct {
		probeSQL  string
		updateSQL string
	}{
		{
			probeSQL:  "SELECT 1 FROM probe_runs WHERE review_status IS NULL OR review_status = '' LIMIT 1",
			updateSQL: "UPDATE probe_runs SET review_status = 'auto_approved' WHERE review_status IS NULL OR review_status = ''",
		},
		{
			probeSQL:  "SELECT 1 FROM panda_artworks WHERE review_status IS NULL OR review_status = '' LIMIT 1",
			updateSQL: "UPDATE panda_artworks SET review_status = 'auto_approved' WHERE review_status IS NULL OR review_status = ''",
		},
		{
			probeSQL:  "SELECT 1 FROM probe_runs WHERE attempt_no IS NULL OR attempt_no <= 0 LIMIT 1",
			updateSQL: "UPDATE probe_runs SET attempt_no = 1 WHERE attempt_no IS NULL OR attempt_no <= 0",
		},
		{
			probeSQL:  "SELECT 1 FROM panda_artworks WHERE attempt_no IS NULL OR attempt_no <= 0 LIMIT 1",
			updateSQL: "UPDATE panda_artworks SET attempt_no = 1 WHERE attempt_no IS NULL OR attempt_no <= 0",
		},
		{
			probeSQL:  "SELECT 1 FROM svg_prompt_configs WHERE auto_approve_min_tokens IS NULL OR auto_approve_min_tokens <= 0 LIMIT 1",
			updateSQL: "UPDATE svg_prompt_configs SET auto_approve_min_tokens = 2000 WHERE auto_approve_min_tokens IS NULL OR auto_approve_min_tokens <= 0",
		},
	}
	for _, c := range checks {
		var marker int
		err := gdb.Raw(c.probeSQL).Scan(&marker).Error
		if err != nil {
			return err
		}
		if marker == 1 {
			if err := gdb.Exec(c.updateSQL).Error; err != nil {
				return err
			}
		}
	}
	return nil
}
