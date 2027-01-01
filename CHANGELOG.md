# 更新日志

## 2027-01-01

### feat: 支持飞书登录，登录方式可在系统设置里切换

- 右上角菜单新增「系统设置」（仅管理员），登录方式可选：仅账号密码（默认）、仅飞书、两种都可以。保存后本实例立即生效，其它实例最多 30 秒后生效。
  选「仅飞书」时，管理员仍可在登录页点「管理员密码登录」。
- 飞书用户首次登录自动注册为普通用户，用户名取飞书姓名（重名加数字后缀），没有项目权限，由管理员在「用户管理」里授权。
  「用户管理」可按姓名、用户名搜索，飞书用户带「飞书」标记。
- 已有账号登录后可在右上角菜单「绑定飞书」，绑定后用飞书登录的就是原账号。
- 只允许同一企业的飞书用户登录：第一个登录或绑定成功的飞书用户所在企业会被记下，更换 App ID 后重新确定。
- App Secret 存在数据库 `wf_system_settings`，接口和页面不返回；飞书应用的重定向 URL 填 `<站点访问地址>/api/login/feishu/callback`。
- 表结构（启动时自动处理）：`wf_users` 增加 `feishu_id`，新增 `wf_system_settings`。

### fix: 用户管理里禁用用户不生效

- 编辑用户时把状态改为「禁用」原来不会保存，现在立即生效，该用户已登录的会话同时失效；不能禁用自己。新建用户时选「禁用」同样生效。

### feat: node / activity 日志表和 binlog 自动压缩

- 每日清理任务（启动 1 分钟后执行一次）把 `wf_node_logs`、`wf_activity_logs` 改成 InnoDB 压缩表，约省一半空间；只改一次，之后新建的分区自动压缩。
- 重建期间可以正常读写，不影响服务启动；需要临时占用额外磁盘，表很大时建议低峰期发布。
- 手工执行过 `ALTER TABLE ... ROW_FORMAT=DYNAMIC` 的表不会再自动压缩。
- 同时执行 `SET PERSIST binlog_transaction_compression = ON` 开启 binlog 压缩（MySQL 8.0.20 以上）。**对整个 MySQL 实例的所有库生效**，
  上线前要确认从库和数据同步工具能读取压缩的 binlog。数据库账号没有 `SYSTEM_VARIABLES_ADMIN` 权限时只记警告日志，由 DBA 手工开启。
- 要关闭 binlog 压缩，执行 `SET PERSIST binlog_transaction_compression = OFF`，程序不会再打开（不要用 `SET GLOBAL`，次日会被重新打开）。

## 2026-12-31

### feat: DSL Preview 支持粘贴 DSL 并保存为草稿

- 根链编排页的 DSL Preview 可以直接粘贴或修改，内容改过后出现「保存为草稿」按钮，收起时隐藏。编辑发布版本和子链时不提供。
- 保存时先把上次的草稿存到发布记录（新的主版本，名称加「（草稿）」，状态为编辑中，不影响线上），再用粘贴的 DSL 更新当前草稿，两步要么都成功要么都不变。
  上次的草稿和已有版本内容相同时不重复存档。
- 只替换流程内容，根链 ID、名称、Chain Key 不变。JSON 格式不对、节点或子链在本项目不存在时拒绝保存；
  节点编号相同但定义不同时，列出差异，确认后以本项目的定义为准。
- 复制的 DSL 补上返回值定义和最长执行时间；条件判断、参数输入、循环、调用根链节点的配置写到和保存后一致的位置。
- 新增接口 `POST /api/root-chains/{chain_id}/import-dsl`。

## 2026-12-30

### feat: 没有生效版本时，发布的版本直接生效

- 从草稿发布、发布编辑后的版本、发布子版本时，如果该根链还没有生效版本，发布的版本直接生效；已有生效版本时仍不自动切换，需点「设为生效」。
- 保存为「编辑中」的版本不会生效。
- 根链列表的「发布」按钮改为浅红色，发布记录里的「设为生效」按钮改为浅绿色，与「历史」「当前生效」标签同色。
- 发布记录里编辑中版本的「发布」按钮改为浅红色，和根链列表的「发布」按钮一致；发布后才显示「设为生效」。

## 2026-12-25

### fix: 完善生效版本的选取、切换检查和根链选择框

- 启动时根链没有生效版本的，取生效时间最新的版本设为生效；都没有生效时间的，取版本号最大的（均不含编辑中的）。
- 设为生效、回滚前重新做一次发布检查（子链单出口、循环节点、调用根链的入参和循环调用），不通过则拒绝，线上版本不变。
- 选择要调用的根链、循环体根链时，只列出有生效版本的；根链列表接口新增字段 `effective_version`。

### fix: 回滚到正在停止的版本时，新请求不再报错

清理旧版本时，旧引擎要等存量流程跑完（最长 30 分钟）才移出引擎池，期间拒绝新请求。此时回滚到该版本，
新请求会按同一个 key 取到这个旧引擎，报 `engine is shutting down`。
引擎池 key 末尾由发布时间改为加载时间，重新加载时用新 key，与正在停止的旧引擎互不影响。

### feat: 草稿发布改为手动生效，重启时预加载生效版本

- 从草稿发布根链后不再自动生效，需在发布记录里点「设为生效」；草稿与最近发布的主版本内容相同时拒绝重复发布。
- 发布表新增 `effective_at`（生效时间，启动时自动加列），设为生效 / 回滚时写入。
  数据库里误出现多条生效记录时，取生效时间最新的一条。
- 列表「Root 引用」悬停框的版本号改为当前生效版本（原为最新发布的主版本），没有生效版本的显示「未生效」；
  接口字段 `latest_version` 相应改为 `effective_version`。
- 服务启动时先把每条已启用根链的生效版本加载到引擎池，再开始接收请求（最长 20 秒，单条失败不影响启动）。
  发布过但没有任何生效版本的根链，启动时自动选一个版本设为生效（选取规则见上一条更新）。

## 2026-10-03

### feat: 新增内置返回值节点 custom/ReturnValue（多分支动态根返回值）

根链返回值原先只能按静态占位符配置单一取值来源，无法支持「多分支各自返回不同值」。
新增内置节点类型 `custom/ReturnValue`：

- 该节点作为一条**普通 NodeDef 入库**（`workflow_service.ListNodes` 幂等 seed：
  `ensureBuiltinReturnNode` 通过 `nodeRepo.ExistsByType` 判断、缺失则 `NextNodeID` 生成
  `N0000xx` 形式的 node_id、kind=`return`），与其它节点完全一致；
- 编排页添加时按通用路径生成实例 ID（`nodeId__随机段`），不再显示成类型名
  `custom/ReturnValue`，节点库也无需前端合成注入（由 DB NodeDef 提供）；
- 其参数面板**动态取自根链返回值定义**（`_orchRootResponses` 的 key/label/type，
  `getOrchInstanceParams` 对 `inst.type === 'custom/ReturnValue'` 返回根返回值 key），
  每个 key 的取值**沿用现有节点参数写法**（`{{steps.<节点ID>.responses.<key>}}` /
  `{{arguments.<key>}}` / 字面量），存于该实例的 `node_param_overrides`；
- 运行期 `OnMsg` 复用 `GetActivityParam` / `replaceBindConfig` 解析各 key 取值
  → 写入 `FlowContext.Responses`；仅被实际执行的分支触达，天然实现
  「执行分支胜出 / 最后写入者覆盖」；
- 同步调用方仍从返回值读取，调用方式不变。

**builder 路径**：返回值节点走通用 `buildRuleNodes`（按 `NodeParamOverrides[instanceId].value`
注入 `arguments`），不再有专门的 `buildReturnNodes` / `overrideValueString`。
`reconcileNodeParamOverrides` 恢复通用逻辑（查不到 `baseId` 即丢弃），
因返回值节点已是真实 NodeDef（Params 为空 → `len(defaults)==0` 分支原样保留覆盖），
无需针对内置节点的特殊分支。

**废弃静态 root_responses 取值**：`workflow_service.go` 中 `fillRootResponses` 及其静态解析链路已移除，
返回值完全由节点运行期写入，与 DSL 配置强一致。根返回值 Key 定义契约（`RootResponseItem`）保留，
仍用于编排参数面板与节点读取。

## 2026-10-02

### feat: 运行日志保留天数配置 + 每日自动清理

为避免 `wf_activity_logs` / `wf_node_logs` 日志无限增长，新增配置项
`custom.normal.workflow_log_retention_days`：

- 未配置：默认保留半年（180 天）；
- 配置 < 10 天：按 10 天处理（最小值）；
- 配置 >= 10 天：按配置值生效。

管理端（`WebServer`）启动时启动一个每日清理任务（启动后延迟 1 分钟首跑，之后每 24h
执行一次），按保留天数删除两张表中 `created_at` 早于截止时间的日志；进程退出
（`Shutdown`）时通过 context 取消停止。repo 层新增 `ActivityLogRepo.DeleteOlderThan` /
`NodeLogRepo.DeleteOlderThan`。

配置在进程内只读取一次，修改 app.yaml 需重启生效（与根链引擎池等策略一致）。

## 2026-10-01

### feat: 根节点返回值定义（Root Chain 返回结构 + 转换类型）

**背景**
`ExecuteRootChainByID` 返回 `FlowContext`，其中只有 `Steps`（每个节点的 arguments / responses），
**根节点级的 `Responses` 一直为空**，调用方拿到结果后必须自己从 steps 里按节点 ID 翻找想要的值，
节点 ID 带随机后缀（`N000004__ab12c`）时尤其痛苦，且返回结构与下游期望的格式常常不一致。

**方案**
在编排页（仅 Root Chain）新增「根节点返回值定义」栏目，像节点参数配置那样逐字段配置：
字段名 / 说明 / **转换类型** / 取值来源。执行结束后按定义把占位符替换为真实值、按类型转换，
写入 `FlowContext.Responses` 返回。

**取值来源（可引用链上任意节点，不限于上游）**
- `{{steps.<实例ID>.arguments.<key>}}` / `{{steps.<实例ID>.responses.<key>}}`
- `{{steps.<实例ID>.responses}}`：整个返回值
- `{{arguments.<key>}}` / `{{<key>}}`：调用入参
- 占位符与文本混排时按字符串替换（如 `共 {{steps.N1.responses.total}} 条`）
- 不含占位符 → 字面量；取不到 → 空串（保证返回结构完整）

**转换类型**：`不转换 / string / int64 / float64 / bool / slice / map / formula`
（与节点参数、Activity 返回值的类型候选保持一致）。

**存储与生效路径（关键设计）**
- 定义写入 **DSL 的 `ruleChain.additionalInfo.root_responses`**（rulego 扩展字段，不影响引擎执行）。
  这样草稿执行与**发布版本执行（发布快照只要带 `dsl_json`）都自动生效**，无需给执行函数加参数。
- 同时在 `wf_root_chains.root_responses` / `wf_root_chain_releases.root_responses` 存一份 JSON，
  供编排页回显与发布快照溯源（AutoMigrate 自动加列）。
- `PublishRootChain` 拷贝该字段；`rootChainContentEqual` 比较 DSL，改了返回值定义即 DSL 变化，
  可正常发布新版本。

**后端改动**
- `types.go`：`RootResponseItem` + `RootResponseType*` 常量；`BuildRequest.RootResponses`、
  `RootChainDef/RootChainReleaseDef.RootResponses`。
- `models/root_chain.go` / `models/release.go`：新增列与 ToDef/FromDef。
- `repo/root_chain_repo.go`：Update 显式列 map 补 `root_responses`（漏加则不持久化）。
- `builder/dsl_builder.go`：`normalizeRootResponses`（去空 key + trim）+ `injectRootResponses`
  （写入 DSL；无定义时清掉残留），序列化进 def。
- `service/workflow_service.go`：`ExecuteRootChainByID` 执行成功后调用 `fillRootResponses`；
  配套 `parseRootResponsesFromDSL` / `resolveRootResponseValue` / `lookupContextPath` /
  `convertRootResponseValue`。无定义或解析失败**不改动 Responses**，不影响执行结果。
- `web/server.go`：`executeRequest` 增加 `root_responses` 并透传给 `BuildRequest`。

**前端改动**
- `orch.html`：新增「根节点返回值定义」区块（`root-only`，子链目标下隐藏）。
- `common.js`：`_orchRootResponses` 状态 + `renderOrchRootResponses` / `addOrchRootResponseRow` /
  `removeOrchRootResponseRow` / `collectOrchRootResponses` / `applyOrchRootResponses` /
  `refreshOrchRootResponseCandidates`；保存 body 带 `root_responses`（子链目标传空数组），
  两个根链加载入口（`loadRootChainToOrch`、`orchLoadRootChainById`）回显。
- 引用对象为**链上所有节点/子链**（`getOrchAllNodeCandidates`），区别于节点参数配置的
  「仅上游」（那里因取值时机在前，只能引用祖先）。

**测试**
- `workflow/service/root_responses_test.go`：引用节点入参/返回值、调用入参、slice、固定值转换、
  混排替换、取不到值、无定义不改 Responses、DSL 反序列化回读。
- `workflow/builder/root_responses_test.go`：注入 DSL、空定义清理、字段 trim。

---

## 2026-09-30

### feat: Activity 离线告警（按环境开关 + 仅告警已发布的 Activity）

**背景**
worker 通过 Redis 心跳上报存活状态（每 10s 一次），管理端只在列表里展示心跳比例，
activity 的 worker 挂掉后**没有任何主动通知**，往往等流程调用失败才发现。

**告警判定（四条同时满足才告警，避免噪声）**
1. 总开关：`custom.normal.activity_offline_alert_enabled`（默认 true）；
2. 环境开关：该环境告警配置 `alert_config.enabled = true`（**逐环境开关**，用于屏蔽测试/开发环境）；
3. 已发布上线：activity 出现在当前生效版本的根链发布快照中（含子链传递引用）；
4. 曾经在线：收到过心跳，但已超过阈值时间未再收到 ——
   **从未上报过心跳的不告警**（那属于「还没部署 / 已废弃」，不是「运行中掉线」）。

**环境级告警配置（JSON 持久化，页面可配）**
> 初版只做了 `AlertEnabled` 布尔列，用户反馈两点：① 编辑已配置环境时没有配置告警的入口；
> ② 告警配置（通道 / 机器人地址 / 阈值 / 提醒间隔）需要能**逐环境配置并存为 JSON**，
> 巡检时扫描「开启告警的环境」，按各自配置发到对应的飞书群。故改为 JSON 配置。

- 类型：`types.go` 新增 `EnvAlertConfig`（`enabled` / `channel` / `webhook` /
  `threshold_seconds *int` / `remind_minutes *int`）+ `AlertEnabled()` / `EffectiveChannel()`；
  `EnvConfigDef.AlertConfig *EnvAlertConfig` 取代布尔列。
  **指针语义**：阈值/间隔为 nil 表示「回落全局」，显式 0 表示「只提醒一次」，两者必须可区分。
- 存储：`wf_env_configs.alert_config` **text（JSON 串）**，`models.EnvConfigModel.ToDef/FromDef` 负责序列化；
  AutoMigrate 自动加列。
- 查询：`EnvConfigRepo.ListAlertEnvs`（SQL 先过滤 `alert_config` 非空 → 内存判 enabled，
  因为 JSON 内的 enabled 无法直接 SQL 过滤）→ `WorkflowService.ListAlertEnvs`。
- 后台巡检：新增 `AlertEnvLister` 可选接口，收集器 `alertEnvs()` 优先用它，否则回退全量列表过滤。
  `refreshMonitored` 把每个环境配置合并为 `envAlertSetting`（环境值优先、回落全局）；
  判定阈值与提醒间隔**按环境各自取值**，告警**按 webhook 分组发送**（专属群 or 全局发送器），
  避免跨环境的告警串群。
- 发送器缓存：`feishuSenderFor(webhook)` 按地址缓存 `feishuAlertSender`（同群只构造一次）；
  webhook 为空则走全局 `SendAlert`。
- 前端：已配置环境表格新增「告警」列（开/关徽标）+ 操作栏「🔔 告警」按钮 → `#env-alert-modal`
  告警设置弹窗（启用 / 通道 / Webhook / 阈值 / 提醒间隔），保存到 `alert_config`。
  **注意：环境面板 DOM 在 `index.html` 与 `orch.html` 各一份，弹窗也要两处都加。**
  `saveEnvConfig` 保存环境表单时**必须带上原 `alert_config`**，否则会被清空。
- `envConfigRequest.alert_config` 透传；`web/server.go` 同步。

**后端实现**
- `workflow.TestRedisConnect` 同文件新增：
  - `PublishedActivityLister` 接口 + `service.ListPublishedActivities(project)`：
    复用 `buildPublishedRefIndex` 的 activity 键（`ns\x00name`）拆分得到已发布 activity 列表；
  - `hbLast`（key=`project|env|ns|name` → 最近心跳时间戳，**不随 1 分钟窗口裁剪**）：
    `hbCache` 会在 2 分钟后丢弃数据，仅靠它无法判断「曾经在线但已掉线」；
  - `refreshMonitored()`：每 5 分钟重建监控集合 = 开启告警的环境 × 该项目已发布 activity
    （发布快照是项目级，心跳按 project+env 上报，故需展开为 env 维度）；
    关闭告警/下线后同步清理对应离线状态；
  - `checkOfflineActivities()`：每 30s 巡检，状态机 `activityOfflineState`
    （首次告警 → 按 `remind` 间隔重复提醒 → 恢复通知 → 持续离线超 24h 自动停止提醒防刷屏）；
  - 汇总成一条告警（最多列 20 条，其余省略），异步发送，不阻塞巡检。
- **告警通道**：新增 `workflow.SendAlert(ctx,title,content)` + `SetAlertSender`，
  与既有飞书机器人（`SetFeiShuAlertWebhook`）共用同一个 `commnode.AlertSender`；
  未配置 webhook 时静默 no-op（仅记日志）。
- 收集器构造改为 `NewActivityCollectorWithAlert(..., pubLister)`，
  `web/server.go` 传入 `svc` 启用；`pubLister=nil` 时完全不启用离线告警（旧行为）。

**配置（app.yaml `custom.normal`）**
- `activity_offline_alert_enabled`（默认 true）、`activity_offline_alert_threshold_seconds`（默认 60）、
  `activity_offline_alert_remind_minutes`（默认 30，0=只提醒一次）。
  与引擎池策略一样走 sync.Once，**改配置需重启**。

**排查「hbLast 为什么为空 / 为什么不告警」**
- 新增 `OfflineAlertStatus()` 诊断快照 + `GET /api/offline-alert/status`（**仅 admin**）：
  `alert_envs` / `no_redis_env` / `published_error` / `monitored` / `heartbeat_keys` / `matched` / `offline`。
  判读顺序：alert_envs 空 → 没环境开启告警；no_redis_env 非空 → 开启了告警但采集不到心跳；
  monitored=0 → 该项目没有已发布 activity（根链未发布或查询出错）；
  heartbeat_keys=0 → 一个心跳都没收到；matched=0 → 监控对象与心跳的 `project|env|ns|name` 对不上。
- 巡检时若 monitored 或 matched 为 0，节流（5 分钟）输出一条 Warn 日志，直接带上上述字段。
- **fix（漏报）：服务重启后原本就离线的 activity 不告警** ——
  初版把「曾收到过心跳（`hbLast` 有记录）」作为告警的必要条件，导致**服务重启后 `hbLast` 为空、
  原本一直就没连上来的 activity 完全不会被告警**，而这恰恰是最该报的场景（用户指出）。
  判定改为「无有效心跳」两种情形都算离线：
  - **曾在线后掉线**：`hbLast` 有记录且 `now - 最后心跳 ≥ 阈值`（原逻辑）；
  - **从未收到心跳**：`hbLast` 无记录 —— 新增，覆盖重启后仍离线的场景。
  为防大面积误报，后者需满足两个前提：
  ① `setting.hasRedis`：环境必须有可用的 Redis 监听任务，否则管理端根本采集不到心跳，
  「无心跳」不能作为离线依据（否则会把该环境全部已发布 activity 误报一遍）；
  ② 超过纳入宽限期 `offlineStartupGrace`（2 分钟，从**首次纳入监控**起算，不随 5 分钟刷新重置）——
  服务刚启动 / 环境刚开启告警时心跳还没采集上来，需等待。
- 告警文案区分两者：`从未上报心跳`（多为 worker 未启动或心跳 Redis 配置不一致）vs `已离线 X`（运行中掉线）；
  恢复通知标注「恢复前状态」。新增 `TestNeverOnlineAlert` 覆盖四种组合。
- **fix（会崩进程的缺陷）：`parseNamespace` 越界 panic** ——
  原实现 `if len(parts) >= 2 { return parts[1], parts[2] }`：namespace 只有两段（如 `workflow/demo`，
  缺少 env）时取 `parts[2]` 直接 **index out of range**；该函数在心跳扫描**协程**里调用，
  goroutine 的 panic 无法被外层 recover → **整个进程崩溃**，自然 `hbLast` 恒为空。
  已改为按段数 `switch` 安全返回（1 段 / 2 段 / 3 段分别处理），并补 `TestParseNamespaceSafe`。
- **fix（真实缺陷）：心跳扫描用了 `t.env` 而非 key 里的 env** ——
  多个环境常共用同一个 Redis（或同一 DB），SCAN 会把其它环境的心跳 key 一起扫出来；
  一律记为 `t.env` 会把 test 的心跳当成 prod 的，既串环境，也让离线判定拿不到真实数据。
  改为从 key 的 namespace 解析 env（`parseNamespace` 第二个返回值），空则回退 `t.env`。

**测试**
- 新增 `workflow/activity_collector_offline_test.go`：覆盖首次告警 / 恢复通知 /
  未开启告警环境不告警 / 从未上报心跳不告警 / 重复提醒间隔 / 关闭开关后清理状态 /
  环境级阈值与提醒间隔覆盖全局（`TestEnvAlertSettingOverride`）。

---

## 2026-09-27

### fix: 节点参数配置列表标题不跟随图上改名，仍显示节点定义旧名

**现象**
在右侧 Live Preview 用 🔀 编辑改了实例名称后，「节点参数配置」列表的标题仍是**节点定义的原名**。

**原因**
`renderOrchParamOverrides` 的 header 直接取 `def.name`（**节点定义名**），没有走实例生效名。
同一页面其它位置（已选节点表、Live Preview、Connections 下拉、引用节点候选）都是
`inst.name` 优先，只有这一处漏了。

**修复**
- 新增 `orchInstanceDisplayName(inst, def)`：
  `_orchNameOverrides[instanceId]`（本链名称覆盖）→ `inst.name`（保存时在内存中同步）→ `def.name`（节点定义兜底）。
- 参数列表标题改为 `esc(orchInstanceDisplayName(inst, def))`。
- `saveOrchSwitchOverride` 改名保存后补 `renderOrchParamOverrides()`，否则标题要等连线变化才重渲染。

---

### fix: Live Preview 横向滚动条远离图片底部（预览区高度贴合流程图）

**现象**
图一多（尤其是横向很宽）会出现两个滚动条，拖横向滚动条要先把页面滚到很下面才够得着。

**原因**
- `.orch-preview-scale` 写死 `height: 100%`，而 `.orch-preview-area` 又是 `flex: 1` 把剩余高度撑满；
- 图片比预览区矮时，图片下方全是空白，横向滚动条落在**预览区底部**，离图片最下端很远。

**修复（初版）**
- CSS：`.orch-preview-scale` 改为 `height: auto`（高度交由 JS 按 mermaid 实际高度贴合）。
- JS 新增 `syncOrchPreviewSize()`：缩放层高度 = mermaid 布局高度；预览区高度 = 图片可视高度 + 2px，
  并取上限 `orchPreviewMaxHeight()`（视口剩余空间 - 24px）。
- **必须同时把预览区改成 `flex: 0 0 auto`** —— 原来 `flex: 1` 的 `flex-basis: 0%` 会直接覆盖 `height`，
  只设高度不生效；并清掉只读模式的 `min-height: 70vh`，否则高度仍被撑开。
- 触发点：`applyOrchPreviewScale()`（缩放/复位）、`renderOrchPreview()` 渲染后 + 80ms 延迟再贴合一次
  （mermaid 布局可能稍晚稳定）、`window resize` 节流 150ms。

**修正（用户反馈）：`#orch-preview` 不要设高度**
> 上面的做法给预览区写死了高度 → 图一高就**又出现纵向滚动条**，默认打开也要滚；
> 而用户希望纵向交给页面滚动条，只保留横向滚动（否则宽图会把页面撑开）。

- `syncOrchPreviewSize()` 不再设置 `area.style.height`：改为 `height: auto` + `maxHeight: none`。
- 高度贴合换一种做法：**缩放层 `height = layoutH` + `margin-bottom = layoutH × (scale - 1)`**。
  `transform` 不影响布局，内容盒仍是 `layoutH`、视觉上是 `layoutH × scale`；
  用 margin 补/抵掉差值（放大为正、缩小为负），使内容盒高度恰好 = 图片可视高度 ——
  横向滚动条正好落在图片最下端，纵向永不溢出（高图由页面滚动条承接）。
- 删除 `orchPreviewMaxHeight()`（不再需要高度上限）。
- 空态一并还原 `height / maxHeight / flex / minHeight` 与缩放层的 `marginBottom`。
- 空态（无节点）时还原 `height / flex / minHeight`。

---

### fix: 节点参数配置列表的名称 / instanceId 无法选中复制

**原因**
`.override-node-header` 整行是 `user-select: none`（避免点击折叠时误选文字），
导致行内的名称与 instanceId 也一起选不中。

**修复**
- CSS：新增 `.override-node-header .ov-copyable { user-select: text; -webkit-user-select: text; cursor: text; }`
  单独放开名称与 instanceId（header 其余区域仍不可选，不影响折叠点击体验）。
- 名称 `.ov-inst-name` 与 ID `.ov-inst-id` 加 `ov-copyable` 类 + `title="点击可选中复制"`。
- `toggleOrchParamBlock(header, id, ev)` 增加事件参数：点击落在 `.ov-copyable` 上时
  **只选中文本、不折叠**（否则拖选完一松手就折叠了，等于还是复制不了）。
  inline onclick 需显式传 `event`。

---

## 2026-09-24

### feat: 编排页 Connections 自定义关系缺失路由条件（switch_condition）校验提示

**背景**
Connections 的 relationType 允许填自定义关系（如 `K1`、`Stream`、业务分支名）。这类关系只有靠起点节点的
`switch_condition` 路由才会产生；若起点没有配置 `switch_condition`，运行时该分支**永远不会命中**，
而页面此前没有任何提示，极易漏写。`Success` / `Failure` 是默认分支，不需要路由条件。

**规则**
- `relationType` 留空视为 `Success` → 不校验；
- 值为 `Success` / `Failure`（忽略大小写）→ 不校验；
- 其余值 → 起点必须配置 `switch_condition`（实例覆盖 `node_switch_overrides` 优先，其次节点定义）。

**实现（`web/assets/common.js`）**
- `orchConnNeedsSwitch(type)`：判断该关系是否需要路由条件。
- `orchInstanceSwitchText(instanceId)`：取实例生效的 `switch_condition`（覆盖优先，回退节点定义，
  按 `instanceId.split('__')[0]` 回查 `_orchNodes`——实例摘要对象无 `configuration`）。
- `orchConnFromKind(fromId)`：区分起点类别，避免误报 ——
  `node`（Activity / CondSwitch，可配路由）、`sub`（Sub Chain，无法配置）、
  `unsupported`（其它节点类型，不支持该字段）、`unknown`（未找到定义，无法校验）。
  实例摘要无 `type` 时回查节点定义兜底。
- `refreshOrchConnWarns()`：逐行刷新警告，返回**必须修复**的问题列表（仅 `node` 类且条件为空算 error，
  其余只橙色提示不拦截）；触发点：`addOrchConnRow`、`onOrchChange`、`refreshOrchConnOptions`（改完覆盖即时生效）。
- 行内 `⚠️ 缺路由条件` 按钮（`onOrchConnWarnClick`）点击直接拉起该实例的 switch 编辑器（`orchOpenNodeSwitchEditor`）。
- Connections 区块顶部汇总条 `#orch-conn-cond-summary`（`orch.html` 新增容器）。
- 保存拦截：`generateOrchRootChain` 中若存在 error 级问题，滚动定位到首行并 `confirm` 二次确认，
  列出「起点 → 关系」清单；取消则不保存。**保留强制保存通道**，避免历史脏数据完全无法保存。

**样式（`web/assets/common.css`）**
- `.orch-cond-warn`（红）/ `[data-level="warn"]`（橙）、行高亮 `.conn-row-cond-error` / `.conn-row-cond-warn`、
  汇总条 `.orch-cond-summary`。

**fix（次日）：误报「缺路由条件」**
现象：24 条自定义关系全部报缺 `switch_condition`，但起点节点明明都配了。
根因两处：
1. **`window._orchNodes` 恒为 `undefined`** —— `_orchNodes` / `_orchSubChains` 是本文件顶层 `let` 声明，
   **不会挂到 `window`**（与 `window._orchNodeInstances` 那种显式赋值不同）。新函数里写 `window._orchNodes`
   → 节点定义永远取不到 → 一律判成空。同理 `window._orchSubChains` 导致起点是子链时也被误判。
   新增统一入口 `orchNodeDefById(nodeId)`（优先词法变量，兼容 `window._orchNodes`），
   并顺带修掉 `orchOpenNodeSwitchEditor` 里同一处历史写法。
2. **判定源不对**：应以「本页该实例实际生效的配置」为准，即 `_orchSwitchOverrides`（页面 🔀 编辑写入、
   保存到 `node_switch_overrides`）优先，其次才是节点定义默认值。改为 `orchInstanceSwitchInfo(instanceId)`
   返回 `{known, text, from}`，`from` 区分 `override` / `def`，提示文案里写明来源。
- 另：`known=false`（节点定义不在缓存中，如节点已禁用）时**只给橙色提示，绝不判为空**，避免误报。

---

### feat: Connections 默认分支（Success/Failure）仍配了路由条件时提示冲突

**背景**
`switch_condition` 一旦非空，节点输出就按条件走**自定义分支**（bool→True/False、字符串→同名分支），
只有在表达式结果既非 bool 又非字符串时才回落到 `Success` / `Failure`。
所以若把 relationType 改回 `Success` / `Failure`（或留空，等价于 Success）而起点仍留着路由条件，
该连线**大概率不会命中**，流程悄悄走错且很难排查。

**规则**
- `relationType` 为 `Success` / `Failure`（忽略大小写）或留空 → 检查起点**生效的** `switch_condition`；
- 按 `orchInstanceSwitchInfo` 取生效值（本链实例覆盖优先，其次节点定义）；`known=false` 不判（避免误报）；
- 非空 → 橙色 `⚠️ 路由冲突` + 行高亮。

**提示要点（区分来源，给出可操作的清除方式）**
- 来源 `override`（本链实例设置）：可在本页 🔀 清空，但**清空后会回退到节点定义值**，若节点定义也有值需一并清除；
- 来源 `def`（节点默认定义）：需到 Node 编辑页清除，仅在本页清空覆盖会回退回节点定义值。

**实现**
- `refreshOrchConnWarns` 新增反向分支（level `conflict`，与 `warn` 同为橙色、**不拦截保存**），
  冲突列表写入 `window._orchConnConflicts`；
- `updateOrchConnCondSummary(count, conflictCount)` 汇总条改为两段（缺条件红段 + 冲突橙段）；
- `generateOrchRootChain` 保存前按冲突列表 toast 提示（列出 `起点 → 关系（来源）`），**照常保存成功**。

---

### feat: 节点参数配置「引用节点」失效自动展开并提示（保存时统一检查，不阻断）

**背景**
参数来源选「引用节点」后，值形如 `{{steps.<上游节点>.arguments.<key>}}`。若该上游节点后续被删除，
或因连线调整**不再是当前节点的祖先**（移到别的流程分支），运行时根本取不到值，而页面此前仍显示为
「引用节点」，用户无从察觉，保存后问题被固化到 DSL。

**规则**
- 来源为 `upstream`（引用节点）且值非空 → 校验引用目标是否仍在 `getOrchRefNodeCandidates(instanceId)`
  （= 当前节点所有祖先，沿 Connections 反向可达）中；
- 目标不在其中（已删除 / 已移出链路）或值无法解析（历史脏数据）→ 判定失效；
- 空值视为「尚未选择」，不判失效。

**处理（只提示，不改配置）**
> 初版会「自动降级为调用传入」，用户反馈过重：若只是**临时断开连线**（后面还会接上），
> 全部被改写后要重新配置非常繁琐。因此改为**只提示、不改写**。

1. **自动展开**该实例所在的参数块（覆盖持久化的收起状态 `_orchCollapseState`，仅影响本次渲染、不落库）；
2. **保留用户原配置**：来源仍是「引用节点」、值仍是原引用字符串。
   控件走 `renderOrchRefNodeControlBroken` 专用渲染：节点下拉首项为
   `⚠️ <id>（已不在上游）` 并选中，同时**列出当前可用的上游节点**便于直接改选；
   字段下拉只有原引用值一项，保证 `storeParamPreset` 读到的仍是原值（不会被清空或串成别的节点）。
3. **行内红色提示**：`⚠️ 引用的节点 <id> 已不在该节点的上游（已删除或已移出链路），运行时可能取不到值。请重新选择来源，或重新连上连线后本提示会自动消失。`；
4. **Toast 汇总**「有 N 个参数…请确认后重新选择来源」并 `scrollIntoView` 定位到第一个失效参数。

**保存时统一检查（不阻断）**
- `generateOrchRootChain` 中新增 `collectOrchBrokenRefs()`：扫描参数面板当前 UI 状态，
  收集所有来源为 `ref_act` 且引用目标已失效的参数（读 `.param-ref-final`，回退 `.param-value-input`）。
- 有失效项时给出 toast 提示（列出 `实例.参数 → 引用`），但**照常保存成功**。

**实现**
- 新增 `resolveOrchParamPreset(nodeId, key)`：把原内联的「暂存优先 → DSL arguments 兜底」逻辑抽出，
  供渲染与主循环复用（预扫描需要它）。
- 新增 `orchParamRefBroken` / `markOrchParamRefBroken` / `clearOrchParamRefBroken` / `collectOrchBrokenRefs`；
- `renderOrchParamOverrides` 渲染前先预扫描生成 `brokenRefMap`，用于强制展开 + 标记；
- `onParamSrcChange` 开头调用 `clearOrchParamRefBroken`，用户重新选来源后提示即消失；
- 连线恢复后 `renderOrchParamOverrides` 重渲染，目标重新进入候选 → 提示自动消失。

---

### feat: 环境配置 Redis 增加「测试连接」按钮

**背景**
环境的 Redis 配置填完直接保存，只有真正跑起来（MQ worker / 日志收集器）才发现连不上，排查成本高。
需要在保存前就能用当前填写的配置探一下是否可连。

**后端**
- 新增 `workflow.TestRedisConnect(ctx, *RedisConfig)`（`workflow/activity_collector.go`）：
  `redis.NewClient` + `PING`，只读不写；返回 `ok / ping / latency_ms / server_version / db_size`。
  显式 `Dial/Read/WriteTimeout=5s`、`MaxRetries:1` —— 地址写错时快速失败并给出明确错误，
  不等默认重试链（默认多次退避会拖到数秒并刷日志）。
- 新增 `POST /api/env-configs/test-redis`（`web/server.go` `handleTestEnvRedis`）：接收
  `{project, env_name, redis_config}`，ctx 超时 8s，**不落库**。
  连通失败按 **HTTP 200 + `{ok:false, error}`** 返回（用户输入导致的失败不是服务端异常），前端据此展示原因。
  已验证前缀路由 `POST /api/env-configs/test-redis` 与既有 `GET|DELETE /api/env-configs/{env_name}` 不冲突。

**前端**
- Redis 配置卡片底部加「🔌 测试连接」按钮 + 结果区 `#env-redis-test-result`。
  **坑**：环境配置面板在 `index.html`（项目管理）与 `orch.html`（编排）里**各有一份 DOM**，
  只改一个页面另一个就没有按钮，必须同步改。
- `common.js`：新增 `envRedisFormConfig()`（表单取值，与 `saveEnvConfig` 复用）、
  `testEnvRedisConn()`（按钮置灰「测试中…」，结果区分绿/红并 toast，`finally` 恢复按钮）；
  `resetEnvConfigForm()` 一并清空测试结果。
- `common.css`：`.redis-test-ok` / `.redis-test-fail`。

**冒烟**：本机 `127.0.0.1:6379` → `✓ 连接成功 · PING=PONG · v8.0.1 · 6ms · 867 keys`；
错端口返回 `✗ 连接失败：dial tcp …: connect: connection refused`。

---

## 2026-09-23

### fix: 修复发布/回滚后线上仍走旧版本的问题（需重启才生效）

**问题现象**
点击发布后，新的请求仍然执行旧版本流程，只有重启进程后才会走新版本。

**根因**
`InvokeRootChain`（生产 invoke 入口）存在两层**进程内**缓存，且 key 相同（均为 `cacheKey = id.GetUUID(project+"-"+chainKey)`）：

1. `invokeRootChainMapCache`（cmap）—— 缓存解析后的 DSL；
2. rulego 引擎池 —— 缓存**已编译的引擎实例**（`StartWorkFlow` 以 `PoolKey=cacheKey` 注册/获取）。

发布时 `ClearChainRootByKey` 仅清除了第 1 层，第 2 层的旧引擎实例无人清理；而 `StartWorkFlow(UseCache=true)` 命中旧实例后直接复用，
重建分支 `ReloadSelf` 又被 `!actConfig.UseCache` 拦截，导致旧引擎持续执行旧 DSL，只能靠重启清空引擎池。

> 注：`ExecutePublishedRootChain`（`UseRelease=true` 路径）每次请求都会重新加载并重载，本身不受影响。该症状仅出现在 `InvokeRootChain` 路径。

**修复方案**

1. **引擎池 key 带版本号**：`PoolKey` 由 `cacheKey` 改为 `<cacheKey>@<version>`。
   发布后版本号递增 → 新请求必然未命中旧实例 → 用新 DSL 重建引擎 → **立即走新流程**；
   旧实例保留在池中且**不会被 Stop**，正在其上执行的存量流程可安全跑完 → **不会打断任何进行中的流程**。
2. **引擎池版本错峰回收**：新增登记表，按策略回收历史版本实例（详见下方 feat）。
3. **跨副本广播失效**：多副本部署时通过 Redis pub/sub 通知各副本失效本地缓存（详见下方 feat）。

**关键约束**
绝不能直接 `rulego.Del(key)` 清理引擎池：其内部 `Stop(context.Background())` 仅等待 **10s** 即 `ForceStop`，
会强制取消上下文**中断正在执行的长流程**。本方案改用「引擎池 key 版本号化 + 优雅排空」规避该风险。

---

### feat: 引擎池历史版本错峰回收（数量 + 存活时间双策略）

发布/回滚会在引擎池中留下历史版本实例（保证存量流程跑完的代价），需按策略回收，避免无限增长。

**新增配置项**（`app.yaml` → `custom.normal`）

| 配置项 | 默认值 | 说明 |
|---|---|---|
| `root_chain_pool_max_versions` | `5` | 每条根链最多保留的版本实例数（含在线版本）。`0` = 不限制数量，仅按时间清理 |
| `root_chain_pool_ttl_minutes` | `30` | 非在线版本最长存活时间（分钟）。`0` = 不限制时间，仅按数量维持 |

**组合语义**

| 配置 | 行为 |
|---|---|
| 仅数量（ttl=0） | 始终维持该数量，超出部分按发布时间先后**立即**清理 |
| 仅时间（数量=0） | 按发布时间**错峰**清理，**最终只剩在线版本** |
| 两者都配 | 最终保留该数量（含在线），超出部分按时间错峰清理 → 多留版本，**回滚到已存在的版本会更快** |

**清理规则**
- 排序依据 **`release.PublishedAt`（发布时间）而非版本号**：回滚场景下老版本号可能重新成为在线版本，只有发布时间能真实反映先后。
- **错峰**：如需清理 3 个且 TTL=30min，则最早发布的等待 30min 后清理，再过 30min 清下一个，依次进行（非同时过期）。
- **在线版本永不被清理**，保证始终至少保留一个可用版本。
- 优雅排空`poolStopGrace = 30min`：回收前先用长宽限期 `Stop` 让 in-flight 流程自然跑完，再摘除登记，
  规避 `rulego.Del` 内置 10s 超时强制中断的问题。

> 注意：配置在进程内只读取一次（`sync.Once`），修改 `app.yaml` 后需**重启**生效。

---

### feat: 跨副本根链失效广播（Redis pub/sub）

**问题**
DSL 缓存与引擎池都是进程内缓存。多副本部署时，发布请求只会打到其中一个副本，
只有该副本失效缓存并切到新版本，其余副本仍执行旧版本，直到被回收策略清理或重启。

**方案**
新增 `workflow/service/rootchain_pubsub.go`，频道 `workflow:rootchain:invalidate`。

- **复用现有配置，无新增配置项**：直接使用 `env_config` 中各环境已配置的 Redis。
  - 广播端：向该 project 下所有配置了 Redis 的 env 各发一次（按 `addr|db` 去重）；
  - 订阅端：`ListAll` 全部 env 的 Redis，去重后各建一个订阅，每 3 分钟自动对齐 env 增删。
- **防循环**：事件携带 `sender_id`（hostname-pid），订阅端忽略自己发出的消息；且订阅端只失效、不再广播。
- **降级**：Redis 未配置或不可用时仅记录日志并跳过，等同单机行为，不影响主流程。

> 2026-12-25 更新：`root_chain_broadcast_enabled` 已移除，每个实例启动后都订阅、版本变更时都广播，不再需要按部署方式配置；
> `sender_id` 改为每次启动随机生成。

**新增配置项**

| 配置项 | 默认值 | 说明 |
|---|---|---|
| `root_chain_broadcast_enabled` | `true` | 是否启用跨副本失效广播。多副本部署需开启；**单机部署可设为 `false`**，不创建 Redis 订阅与后台协程 |

> 默认 `true` 的原因：多副本若漏配会静默退化成"只切一个副本"的严重问题且不易察觉；而单机设为 `true` 仅多一个降级订阅，无害。

**接入点**
统一入口 `WorkflowService.NotifyRootChainChanged(project, chainKey, reason)`（本地失效 + 异步广播）：
发布（`publish`）、回滚（`rollback`）、设为生效（`set_current`）、删除根链（`delete`）。
关闭广播时 `invalidateBus` 为 `nil`，自动退化为仅本地失效。

---

### fix: 修复回滚到的版本被误清理的问题

发布/回滚/设为生效后，登记表中的「在线版本」仍停留在旧值，导致**回滚到的版本被判定为非在线**而成为清理候选——
与"多留几个版本以便回滚更快"的目标相悖（`max_versions=1` 或 `ttl=0` 时会被立即清理）。

**修复**：新增在线版本未知哨兵 `currentUnknown = -1`。版本变更后标记为未知，
巡检遇到未知状态**保守跳过**，待下次调用重新解析出真实在线版本后恢复巡检。

---

### feat: Nodes / Activities 列表展示「已发布引用」明细

**背景**
此前 node / activity 只有布尔值 `published_in_root_chain`：被引用时按钮置灰，但**看不出被哪些根链引用**，
需要人工逐个反查根链发布快照才能处理，排查成本高。

**后端改动**

- 新增类型（`workflow/types.go`，均为列表接口实时计算、不入库）：
  - `PublishedRootChainRef`：`chain_id` / `name` / `version`；
  - `RefNodeInfo`：`node_id` / `name` / `published`；
  - `NodeDef.PublishedRootChains`、`ActivityDef.PublishedRootChains`、`ActivityDef.RefNodes`。
- `publishedRefIndex` 增加明细索引 `nodeChains` / `activityChains`（键 → 根链集合，去重），
  配套 `addRef`（按根链去重）与 `sortedRefs`（按 `ChainID` 排序，保证前端展示顺序稳定）。
- `ListNodes` 填充 `published_root_chains`；`ListActivities` 填充 `published_root_chains` 与 `ref_nodes`。
- 新增 `buildActivityRefNodes`：构建「activity → 引用它的 Node」索引（`nodeActivityRefs` 解析节点配置），
  并用 `idx.nodes` 标注每个 Node 自身是否已发布，用于区分线上 / 草稿影响面。
  构建失败仅 `Warn` 降级为空列表，**不影响主列表返回**。
- 新增 `NodePublishedRootChains(ctx, project, nodeID)` 便于单节点查询。

> `PublishedRootChains` 与 `RefNodes` 是两个不同维度：前者是**最终生效的根链**，后者是**直接使用该 activity 的节点**，
> 用于在修改 activity 前评估影响范围。

**前端改动**

- Nodes 列表新增「已发布引用」列（7 列 → 8 列）；Activities 列表新增「已发布引用」「引用 Nodes」两列（8 列 → 10 列）。
- 计数 + 悬停浮层（复用 `attachCountPopover`）：
  - 已发布引用：列出根链 ID、名称与版本号（`vN`）；
  - 引用 Nodes：列出 Node ID、名称，并标注 `🔒已发布` / `草稿`，顶部提示「其中 N 个已发布到根链，修改将影响线上」。
- **fix**：修正 Nodes 标签筛选失效问题——原实现取 `r.cells[5]`（实为命名空间列），标签列应为 `cells[4]`。
- Nodes 表格列宽调整：Node ID 与操作列由百分比改为固定像素（`110px` / `300px`），
  避免宽屏留白与窄屏按钮被压缩显示不全；并移除操作列 `<td>` 上的 flex（改为内层 `<div class="actions">`），
  修复 `table-layout: fixed` 下操作列按钮溢出的问题。
