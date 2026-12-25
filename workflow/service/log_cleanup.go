package service

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/rs/zerolog/log"

	"github.com/magic-lib/go-plat-workflow/workflow/models"
	"github.com/magic-lib/go-plat-workflow/workflow/repo"
)

// CleanupExpiredLogs 清理过期的 node / activity 运行日志，并维护已分区表的周分区。
// 项目单独配置了保留天数的按项目，其余用 defaultDays。
func (s *WorkflowService) CleanupExpiredLogs(ctx context.Context, defaultDays int) {
	custom, err := s.projectRepo.LogRetentionDays(ctx)
	if err != nil {
		// 读不到各项目的天数就不清理，避免按全局天数误删保留更久的项目
		log.Error().Err(err).Msg("cleanup logs skipped: load project retention days failed")
		return
	}
	projects := slices.Sorted(maps.Keys(custom))
	days := func(project string) int {
		if d := custom[project]; d > 0 {
			return d
		}
		return defaultDays
	}
	for _, table := range []string{models.NodeLogModel{}.TableName(), models.ActivityLogModel{}.TableName()} {
		n, err := repo.CleanupExpiredLogs(ctx, s.db, table, projects, days)
		switch {
		case errors.Is(err, repo.ErrLogCleanupRunning):
			log.Info().Str("table", table).Msg("cleanup logs skipped: running on another instance")
		case err != nil:
			log.Error().Err(err).Str("table", table).Int64("deleted", n).Msg("cleanup logs failed")
		default:
			log.Info().Str("table", table).Int64("deleted", n).Msg("cleanup logs done")
		}
	}
}
