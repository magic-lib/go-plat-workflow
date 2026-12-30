package service

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/magic-lib/go-plat-workflow/workflow"
	"github.com/magic-lib/go-plat-workflow/workflow/common"
	"github.com/magic-lib/go-plat-workflow/workflow/models"
	"github.com/rulego/rulego"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// TestPublishAndPreloadMySQL 在真实 MySQL 上验证：没有生效版本时发布的版本直接生效，已有的不切换；重启时没有生效版本的根链按生效时间、再按版本号选一个设为生效，
// 设为生效和回滚前重新做发布检查，
// 有多条生效记录时用生效时间最新的，并加载到引擎池。
// 默认跳过；设置 WF_IDSEQ_TEST_DSN（只能指向 test 库）后运行，测试数据用独立项目名，结束后按项目物理删除。
func TestPublishAndPreloadMySQL(t *testing.T) {
	dsn := os.Getenv("WF_IDSEQ_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 WF_IDSEQ_TEST_DSN，跳过 MySQL 发布与预加载测试")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	const project, key = "__publish_preload_test__", "publish_preload_test"
	ctx := context.Background()
	s, err := NewWorkflowService(db)
	if err != nil {
		t.Fatal(err)
	}
	cleanup := func() {
		for _, m := range []any{&models.RootChainReleaseModel{}, &models.RootChainModel{}} {
			if err := db.Unscoped().Where("project = ?", project).Delete(m).Error; err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	}
	cleanup()
	defer cleanup()

	dsl := func(name string) string {
		return `{"ruleChain":{"id":"R_TEST","name":"` + name + `"},"metadata":{"nodes":[{"id":"n","type":"jsFilter","configuration":{"jsScript":"return true;"}}],"connections":[]}}`
	}
	def := &workflow.RootChainDef{Project: project, ChainKey: key, Name: "v1", DSLJSON: dsl("v1"), ConnectionsData: "[]", NodeParamOverrides: "{}", Status: models.NodeStatusEnabled}
	if err := s.rootChainRepo.Create(ctx, def); err != nil {
		t.Fatal(err)
	}
	def, err = s.rootChainRepo.GetByKey(ctx, project, key)
	if err != nil {
		t.Fatal(err)
	}
	publish := func(name string, wantCurrent bool) {
		if err := db.Model(&models.RootChainModel{}).Where("project = ? AND chain_id = ?", project, def.ChainID).
			Updates(map[string]any{"name": name, "dsl_json": dsl(name)}).Error; err != nil {
			t.Fatal(err)
		}
		rel, err := s.PublishRootChain(ctx, project, def.ChainID)
		if err != nil {
			t.Fatal(err)
		}
		if rel.IsCurrent != wantCurrent {
			t.Errorf("v%s 发布后 is_current = %v，应为 %v", rel.Version, rel.IsCurrent, wantCurrent)
		}
		time.Sleep(5 * time.Millisecond) // 保证发布时间有先后
	}
	// restart 用新的服务实例模拟重启，返回加载的发布版本
	restart := func() string {
		ns, err := NewWorkflowService(db)
		if err != nil {
			t.Fatal(err)
		}
		if err := ns.preloadChain(ctx, def); err != nil {
			t.Fatal(err)
		}
		e, ok := ns.chainPoolVersions.Get(cacheKeyOf(project, key))
		if !ok || len(e.versions) != 1 {
			t.Fatal("重启后应只登记一个版本")
		}
		if _, ok := rulego.Get(e.versions[e.current].PoolKey); !ok {
			t.Errorf("v%s 没有加载到引擎池", e.current)
		}
		return e.current
	}
	currents := func() string {
		var vs []string
		if err := db.Model(&models.RootChainReleaseModel{}).Where("project = ? AND is_current = ?", project, true).Order("id").Pluck("version", &vs).Error; err != nil {
			t.Fatal(err)
		}
		return strings.Join(vs, ",")
	}

	clearCurrent := func(set map[string]any) {
		set["is_current"] = false
		if err := db.Model(&models.RootChainReleaseModel{}).Where("project = ?", project).Updates(set).Error; err != nil {
			t.Fatal(err)
		}
	}

	publish("v1", true)
	publish("v2", false)
	if _, err := s.PublishRootChain(ctx, project, def.ChainID); err == nil {
		t.Error("草稿没改时重复发布应拒绝")
	}
	if got := currents(); got != "1" {
		t.Fatalf("首次发布直接生效、再次发布不切换，生效版本 = %q，应为 1", got)
	}
	clearCurrent(map[string]any{"effective_at": nil})
	if got := restart(); got != "2" || currents() != "2" {
		t.Errorf("没有生效版本时重启：加载 v%s，生效 %q，应都是版本号最大的 2", got, currents())
	}

	if _, err := s.SetCurrentRelease(ctx, project, def.ChainID, "1"); err != nil {
		t.Fatal(err)
	}
	var eff []*time.Time
	if err := db.Model(&models.RootChainReleaseModel{}).Where("project = ?", project).Order("id").Pluck("effective_at", &eff).Error; err != nil {
		t.Fatal(err)
	}
	if currents() != "1" || eff[0] == nil || eff[1] == nil || !eff[0].After(*eff[1]) {
		t.Errorf("设为生效后应只有 v1 生效且生效时间更新，实际生效 %q，生效时间 %v", currents(), eff)
	}
	publish("v3", false)
	if got := restart(); got != "1" || currents() != "1" {
		t.Errorf("已有生效版本时重启：加载 v%s，生效 %q，应保持 1", got, currents())
	}

	// 数据库里误改成多条生效：取生效时间最新的 1，而不是 id 或版本号最大的
	if err := db.Model(&models.RootChainReleaseModel{}).Where("project = ?", project).Update("is_current", true).Error; err != nil {
		t.Fatal(err)
	}
	if got := restart(); got != "1" {
		t.Errorf("多条生效时重启加载 v%s，应为生效时间最新的 1", got)
	}
	if list, err := s.releaseRepo.ListCurrentByProject(ctx, project); err != nil || len(list) != 1 || list[0].Version != "1" {
		t.Errorf("生效版本列表 = %+v, %v，应只有 1", list, err)
	}
	if m, err := s.releaseRepo.EffectiveVersionMap(ctx, project); err != nil || len(m) != 1 || m[def.ChainID] != "1" {
		t.Errorf("生效版本号 = %v, %v，应为 1", m, err)
	}
	if list, err := s.ListRootChains(ctx, project); err != nil || len(list) != 1 || list[0].EffectiveVersion != "1" {
		t.Errorf("根链列表 = %+v, %v，生效版本应为 1", list, err)
	}

	// 数据库里误改成全部不生效：取生效时间最新的 1，而不是版本号最大的 3
	clearCurrent(map[string]any{})
	if got := restart(); got != "1" || currents() != "1" {
		t.Errorf("全部不生效时重启：加载 v%s，生效 %q，应为生效时间最新的 1", got, currents())
	}

	// 目标根链不存在的版本：设为生效和回滚都应拒绝，线上版本不变
	bad := &workflow.RootChainReleaseDef{Project: project, ChainID: def.ChainID, Name: "bad", Version: "4", PublishedAt: time.Now(),
		ConnectionsData: "[]", NodeParamOverrides: "{}",
		DSLJSON: `{"ruleChain":{"id":"R_TEST"},"metadata":{"nodes":[{"id":"c","type":"` + common.RootChainCallNodeTypeName + `","configuration":{"` + common.RootChainCallConfigKey + `":"R_NOT_EXIST"}}],"connections":[]}}`}
	if err := s.releaseRepo.Create(ctx, bad); err != nil {
		t.Fatal(err)
	}
	for name, switchTo := range map[string]func(context.Context, string, string, string) (*workflow.RootChainReleaseDef, error){
		"设为生效": s.SetCurrentRelease, "回滚": s.RollbackRootChain,
	} {
		if _, err := switchTo(ctx, project, def.ChainID, "4"); err == nil || !strings.Contains(err.Error(), "未通过发布检查") {
			t.Errorf("%s到有问题的版本：err = %v，应被发布检查拒绝", name, err)
		}
	}
	if currents() != "1" {
		t.Errorf("检查不通过后生效版本 = %q，应保持 1", currents())
	}
	if _, err := s.RollbackRootChain(ctx, project, def.ChainID, "2"); err != nil || currents() != "2" {
		t.Errorf("回滚到正常版本：%v，生效 %q，应为 2", err, currents())
	}

	// 没有生效版本时，发布的是哪个版本就让哪个生效，不管其他版本以前生效过、版本号更大；编辑中的版本不生效
	clearCurrent(map[string]any{})
	if err := db.Model(&models.RootChainReleaseModel{}).Where("project = ? AND version = ?", project, "3").Update("is_editing", true).Error; err != nil {
		t.Fatal(err)
	}
	if rel, err := s.FinishReleaseEditing(ctx, project, def.ChainID, "3"); err != nil || !rel.IsCurrent || currents() != "3" {
		t.Errorf("没有生效版本时重新发布 v3：%+v, %v，生效 %q，应为 3", rel, err, currents())
	}
}
