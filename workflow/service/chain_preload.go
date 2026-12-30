package service

import (
	"context"
	"fmt"
	"time"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/rulegox"
	"github.com/rs/zerolog/log"
)

// preloadTimeout 启动时加载生效版本的总时长上限，数据库慢时不能一直拖着不开始接收请求；没加载到的在首次调用时加载。
const preloadTimeout = 20 * time.Second

// PreloadEffectiveChains 服务启动时把每条已启用根链的生效版本加载到引擎池；
// 发布过但没有生效版本的，先选一个版本设为生效（见 EnsureEffective）。单条失败只记日志，首次调用时会重新加载。
func (s *WorkflowService) PreloadEffectiveChains(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, preloadTimeout)
	defer cancel()
	start := time.Now()

	chains, err := s.rootChainRepo.ListReleasedKeys(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("preload effective root chains: list failed, will load on first call")
		return
	}
	loaded := 0
	for _, c := range chains {
		if ctx.Err() != nil {
			break
		}
		if err := s.preloadChain(ctx, c); err != nil {
			log.Warn().Err(err).Str("project", c.Project).Str("chain_id", c.ChainID).
				Msg("preload effective root chain failed, will load on first call")
			continue
		}
		loaded++
	}
	log.Info().Int("total", len(chains)).Int("loaded", loaded).Dur("cost", time.Since(start)).
		Msg("effective root chains preloaded into engine pool")
}

func (s *WorkflowService) preloadChain(ctx context.Context, c *workflow.RootChainDef) (err error) {
	defer func() {
		// 单条根链的配置异常不能让服务起不来
		if rec := recover(); rec != nil {
			err = fmt.Errorf("panic: %v", rec)
		}
	}()
	version, err := s.releaseRepo.EnsureEffective(ctx, c.Project, c.ChainID, "")
	if err != nil {
		return fmt.Errorf("ensure effective release: %w", err)
	}
	if version != "" {
		log.Warn().Str("project", c.Project).Str("chain_id", c.ChainID).Str("version", version).
			Msg("root chain has no effective release, one was picked and set as effective")
	}
	ruleChain, actConfig, err := s.resolvePublishedRootChain(ctx, c.Project, c.ChainKey)
	if err != nil {
		return err
	}
	actConfig.RootChainDSL = ruleChain
	if actConfig.SubChains, _, err = s.collectSubChains(ctx, c.Project, ruleChain); err != nil {
		return err
	}
	_, err = rulegox.LoadEngine(c.Project, actConfig.PoolKey, actConfig)
	return err
}
