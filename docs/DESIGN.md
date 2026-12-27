# sub2-hub 设计方案

> **项目定位**：面向 `sub2api` + `new-api` 线上体系的伴生增强平台（质量监测 / 可观测性 / 智能调度控制面）。  
> **项目名称**：`sub2-hub`  
> **技术栈**：Go 1.22+ (Gin + GORM v2) · React 19 + TypeScript + Tailwind CSS + shadcn/ui (Bun + Rsbuild) · PostgreSQL 15

---

## 1. 背景与设计原则

### 1.1 解决的问题
线上通过 `new-api` 对外提供「企业线路」，后端经由 `sub2-bridge` 转发至 `sub2api` 管理的多个上游分组与账号池。当前存在三个核心诉求：
1. **不能修改 `sub2api` 源码**：`sub2api` 需要保持官方在线更新能力，所有增强能力必须外部解耦实现；
2. **对内可透视，对外可汇总**：管理员需要监测 `sub2api` 下每个上游分组是否发生「降智」（偷换模型、阉割思考链、推理能力下降、Tool Call 异常），为后续智能分配/切流提供依据；同时在 `new-api` 前端面向用户展示脱敏后的**「企业线路汇总质量看板」**，透明证明企业线路稳定、满血可用；
3. **面向长期增强演进**：一期聚焦 OpenAI 降智监测，后续需平滑扩展 `sub2api` 错误日志分析、被动流量异常识别、告警通知以及与 `new-api` / `sub2api` 的自动联动切流。

### 1.2 架构红线与原则
- **零入侵 `sub2api`**：只通过 `sub2api` 的受限管理员 API（`x-api-key`）和网关接口交互；必要时仅通过独立只读账号查询 `sub2api-postgres`，绝不向 `sub2api` 数据库建表或写入。
- **主网关故障隔离**：独立进程、独立容器运行，定时探测、重计算、容器重启均不影响 `new-api` 的核心转发链路。
- **不复制源业务数据**：分组元数据按需同步/缓存，错误日志与用量日志直接按需只读查询；新项目只存储自身产生的配置与探测结果。
- **复用现有 PostgreSQL 实例**：复用线上 `postgres`（`postgres:15`）容器，新建独立 database `sub2_hub`，零额外数据库容器开销，且与 `new-api` 库完全隔离。

---

## 2. 整体架构与生产拓扑

```mermaid
flowchart LR
    User["终端用户 / 管理员浏览器"] --> NewAPI["new-api (:3000)"]
    User -. "iframe 嵌入 / 独立后台" .-> Sub2Hub["sub2-hub (:8090)"]

    NewAPI -- "1. 签发短时 embed_token" --> User
    NewAPI -. "Phase 3: 质量查询 / 切流联动" .-> Sub2Hub

    Sub2Hub -- "2. 读写自有数据" --> PGMain["postgres:15 (db: sub2_hub)"]
    NewAPI --> PGNewAPI["postgres:15 (db: new_api)"]

    Sub2Hub -- "3. Admin API 同步分组/容量" --> Sub2Bridge["sub2-bridge (:8080)"]
    Sub2Hub -- "4. 网关 API 发送探测请求" --> Sub2Bridge
    Sub2Bridge --> Sub2API["sub2api (:8080)"]

    Sub2Hub -. "5. Phase 2: 只读查询错误/使用日志" .-> Sub2PG["sub2api-postgres (:5432, readonly)"]
    Sub2API --> Sub2PG
    Sub2API --> Sub2Redis["sub2api-redis"]
```

### 2.1 数据边界说明

| 数据类别 | 存储位置 | 访问方式 | 说明 |
| --- | --- | --- | --- |
| `sub2api` 分组与分组下上游渠道配置 | `sub2api-postgres` | **只读 SQL**（`groups` → `account_groups` → `accounts` → `proxies`）+ Admin API 补充状态 | `sub2-hub` **不落库复制 `api_key`**；每次探测在内存中实时读取最新 `base_url`、`api_key`、`model_mapping` 与代理配置 |
| 点对点降智探测请求（`apikey` 上游） | 目标上游 `base_url` | 由 `sub2-hub` **按读取到的配置自行发起请求**（复用该渠道配置的代理） | 100% 精准命中单个上游渠道，不污染 `sub2api` 业务日志与用户限流 |
| 分组抽检请求（可选，`oauth` 账号池） | `sub2api` 网关 | 内网 HTTP (`http://sub2-bridge:8080/v1/...`) | `oauth` 账号池按需走分组抽检，无需重写 OAuth 刷新与 TLS 指纹 |
| `sub2api` 错误日志 / 用量日志（Phase 2） | `sub2api-postgres` | Admin API（`/api/v1/admin/ops/errors`）+ PG 只读账号 | 严禁写入，查询强制带时间范围索引 |
| `sub2-hub` 自有配置与探测历史 | 现有 `postgres` 容器内新建 `sub2_hub` 库 | GORM 读写 | 存分组探测策略、渠道白/黑名单过滤、探测结果、小时级统计、对外线路聚合 |

---

## 3. 分期演进路线

| 阶段 | 核心目标 | 关键交付物 |
| --- | --- | --- |
| **Phase 1（MVP）** | OpenAI 降智监测 + 企业线路聚合看板 + `new-api` 嵌套 | `sub2api` 分组同步、OpenAI 四维探测引擎、对内上游明细台、对外脱敏汇总页、HMAC 嵌入鉴权与 `new-api` 入口 |
| **Phase 2（可观测增强）** | 接入 `sub2api` 错误日志与被动异常分析 | `ops_error_logs` 聚合排障视图、`usage_logs` 的 `upstream_model_mismatch` 统计、飞书/钉钉/Telegram/Webhook 告警 |
| **Phase 3（多模型 + 智能联动）** | 扩展 Claude / Gemini + 自动切流闭环 | 多厂商探针插件、连续降智自动回调 `new-api`（降权/切线）或 `sub2api`（暂停异常账号调度） |

---

## 4. 核心设计一：三层架构与渠道过滤（企业线路 → sub2 分组 → 单上游渠道）

为了贴合 `sub2api`「一个分组下挂多个上游渠道（`accounts`）」的真实结构，并同时满足「对内定位单个降智上游，对外给 `new-api` 展示企业线路汇总」，系统采用三层模型：

```mermaid
flowchart TD
    VL["对外展示线路: OpenAI 企业专线 (脱敏汇总)"]
    VL --> G1["sub2api 分组 #12: openai-enterprise-pool (统一配模型/时间/过滤规则)"]
    G1 -->|"已开启探测"| C1["上游渠道 #201 · 美东直连 A (98.4分 · 满血)"]
    G1 -->|"已开启探测"| C2["上游渠道 #202 · 亚太直连 B (96.9分 · 满血)"]
    G1 -->|"已开启探测"| C3["上游渠道 #205 · 第三方备用 E (46.8分 · 疑似降智)"]
    G1 -. "手动关闭 / 不测" .-> C4["上游渠道 #206 · 低价兜底渠道 (跳过 · 0消耗)"]
    G1 -. "规则过滤 (oauth)" .-> C5["上游渠道 #207 · OAuth 池 (自动跳过)"]
```

### 4.0 分组级自动过滤 + 单渠道手动开关（精细控成本）
1. **自动过滤规则（分组级）**：
   - 仅探测 `sub2api` 中状态为 `active` 且 `schedulable = true` 的渠道；
   - 按类型筛选（默认仅测 `apikey` 类型上游，自动跳过 `oauth`）；
   - 名称关键词黑名单（如包含 `测试`、`兜底`、`mini`、`skip` 自动不测）；
   - 新上游加入分组时的默认策略：支持 `auto`（满足规则自动纳入）或 `manual`（白名单模式：必须手动开启才探测，最省费用）。
2. **单渠道手动开关（逐条控制）**：
   - 分组下每个上游渠道都有独立的「是否参与探测」开关；关闭后调度器直接跳过、零 Token 消耗、不参与汇总分。
   - **点对点直连探测**：对于开启探测的 `apikey` 渠道，`sub2-hub` 在执行探测时从 `sub2api-postgres`（只读）实时取出其 `credentials->>'base_url'`、`credentials->>'api_key'`、`model_mapping` 与关联 `proxies` 配置，**由 `sub2-hub` 自己直接向该上游发探测请求**，不落盘复制明文密钥。

### 4.1 两种视角的数据隔离

| 维度 | 对内管理后台（管理员） | 对外嵌入页 `/embed/line-quality`（普通用户） |
| --- | --- | --- |
| **展示对象** | 每个 `sub2api` 分组（上游）、各模型探测明细 | 逻辑「企业线路」汇总视图 |
| **可见内容** | 分组名/ID、单上游得分、失败维度、原始请求/响应快照、`reasoning_tokens` 曲线、手动隔离开关 | 线路名称、综合状态、分模型质量分、能力维度通过率、24h/7d 健康绿条、最近检测时间 |
| **严格脱敏** | — | **绝不返回** `sub2_group_id`、真实上游名称、上游总数、异常上游详情、探测 Key、原始报错堆栈 |

### 4.2 企业线路汇总状态与评分算法

针对每条「对外展示线路」下的每个模型（例如 `gpt-5.4`）：

1. **确定参与聚合的在役上游池（Active Pool）**：
   - 取绑定关系中 `include_in_public = true` 且上游本身 `enabled = true` 的目标；
   - 若管理员将某个故障上游标记为 `isolated = true`（已从线上摘除/隔离），只要线路下仍存在至少 1 个未隔离的在役上游，该被隔离上游不拖累对外展示分（体现多上游容灾切换后的真实可用性）。
2. **计算两个核心聚合指标**：
   - **健康权重占比（`healthy_weight_ratio`）**：
     $$\text{healthy\_weight\_ratio} = \frac{\sum_{i \in \text{Active}, \text{status}_i = \text{healthy}} w_i}{\sum_{i \in \text{Active}} w_i}$$
   - **有效池加权质量分（`effective_score`）**：
     - 当 `healthy_weight_ratio >= healthy_weight_threshold`（默认 `0.70`）时，说明主服务池健康冗余充足，按健康上游加权平均分作为对外展示分（并可轻微扣减极小比例的波动惩罚，或直接取在役健康池均分，确保用户侧真实感知与线上稳定一致）；
     - 当 `healthy_weight_ratio < healthy_weight_threshold` 时，按全部在役上游加权平均分计算，如实反映线路整体波动。
3. **对外状态判定（阈值按线路可配）**：
   - **满血正常（`healthy`）**：`healthy_weight_ratio >= 0.70` 且 `effective_score >= 85`
   - **轻度波动（`degraded`）**：`healthy_weight_ratio >= 0.40` 且 `effective_score >= 65`（未达到满血正常）
   - **服务异常（`unhealthy`）**：其余情况，或全部在役上游均不可用

---

## 5. 核心设计二：第一期 OpenAI 降智监测引擎

### 5.1 协议与接口支持
`sub2api` 的 OpenAI 分组同时服务于常规 Chat 与 Codex/推理场景，探测引擎必须原生支持两种模式（按探测任务配置）：
- **`responses` 模式**：`POST /v1/responses`（主力适配 `gpt-5*` / `codex` / `o3` / `o4-mini`，支持 `reasoning: { effort: "medium" | "high" }`）
- **`chat_completions` 模式**：`POST /v1/chat/completions`（适配传统 Chat 接口，支持 `reasoning_effort` 参数）

### 5.2 四维防降智评测体系（去探活、可视化证明、防缓存）

> **职责边界**：由于 `new-api` 已有「性能健康」模块负责连通性探活与延迟监控，`sub2-hub` **彻底移除传统探活视图**，100% 聚焦于**模型满血智商与防降智核验**，通过「硬核逻辑题 + 可视化创作样本」双管齐下，让用户一眼确认未降智。

| 探测维度 | 权重 | 检测目标 | 判分与展示机制 |
| --- | --- | --- | --- |
| **1. 模型指纹与思考链校验** | 25% | 抓“偷换模型”与“阉割思考链” | ① 校验响应 `model` 前缀/族匹配；② 当配置了 `reasoning_effort` 时，检查 `reasoning_tokens` 是否 `> 0` 且达标；③ 校验无异常截断 |
| **2. 糖果答题（动态参数化约束推理）** | 35% | 测深层多步逻辑与状态追踪 | 每次探测由 Go 生成器随机产生人名、初始糖果数及 3–4 轮条件转移（含奇偶分支/取整/互换），本地直接算出精确答案，要求严格 JSON 输出并确定性判分。**每次题目唯一，彻底防缓存与背题** |
| **3. 鹈鹕创作（SVG/HTML 代码生成基准）** | 25% | 测空间几何理解、前端编码与审美 | **并非调用图像生成模型**，而是让被测的同一个文本/代码旗舰模型生成「鹈鹕骑自行车」的完整 SVG/HTML 动画代码。程序校验 `<svg>` 结构闭合、矢量元素复杂度与关键部件完整性，并将近期 3 份作品渲染在「创作样本室」供用户肉眼验证。支持独立配置更低频率（如每 2–4 小时）以严控 Token 成本 |
| **4. Tool Calling / Strict Schema** | 15% | 测工具调用与结构化遵循度 | 提供 2–3 个带嵌套参数与枚举值的工具定义 + 边界场景，本地校验 `tool_calls` 结构与参数值 |

### 5.2.1 对外嵌入页单线路/单模型主视觉设计
当 `new-api` 仅对外暴露 1 条企业线路和 1 个旗舰模型（如 `gpt-6.3-astra`）时，对外页面不展示空旷的列表表格，而是采用「单观测对象展示室」布局（多线路时顶部自动出现紧凑切换器）：
1. **顶部观测对象区**：展示企业线路名、满血状态标识、旗舰模型与推理档位；
2. **双列核心观测区**：左侧为「满血综合指数」近 24 次趋势线与思考链完整率（取代传统首字探活曲线）；右侧堆叠「糖果答题」与「鹈鹕创作」通过率卡片；
3. **01 检测时间线**：仅保留「糖果答题 / 鹈鹕创作」双维切换，采用 2 行 × 30 格 = 最近 60 次记录矩阵，支持悬停查详情及查看最新脱敏糖果原题；
4. **02 创作样本室**：大画布直接渲染最近 3 份鹈鹕 SVG 互动动画作品，点击可查看完整画布、结构核验清单与原生 SVG 代码片段。

### 5.3 单次评分与防抖状态机
- **单次探测结果分类**：
  - `pass`（得分 `>= 85` 且未触发红线）
  - `warn`（得分 `65–84`）
  - `degraded`（得分 `< 65`，或触发**硬红线**：模型不匹配 / 要求开启推理但 `reasoning_tokens == 0`）
  - `infra_error`（上游超时、401/403、429、5xx 等非模型质量故障）
- **上游分组状态判定（滑动窗口防抖，避免单次偶发误报）**：
  - 取最近 `N=3` 次有效探测（跳过单次偶发超时，但连续 3 次 `infra_error` 标为 `offline`）：
  - 最近 3 次中有 **≥ 2 次 `degraded`** → 标记为 `suspected_degraded`（疑似降智）；
  - 最近 3 次均分 `>= 85` 且最近 1 次为 `pass` → 标记为 `healthy`（满血正常）；
  - 介于两者之间 → 标记为 `degraded`（轻度波动）。

### 5.4 调度、单模型聚焦与成本控制
- **按上游自定义探测模型（默认只测 1 个旗舰模型）**：
  - 支持任意自定义模型名（如 `gpt-5.4`、`gpt-5.3-codex`、`6.3astra` 等），不写死模型列表；
  - 推荐每个上游只配置 **1 个最强旗舰模型**（旗舰模型满血不降智，通常整个上游池就没问题），大幅压低探测成本。
- **三种灵活定时策略（按任务独立配置）**：
  1. **固定间隔模式（`interval`）**：每 `N` 分钟/小时探测一次（如每 30 分钟、每 2 小时）；
  2. **指定时间段模式（`window`）**：仅在活跃时段内按间隔探测（例如 `09:00–23:00` 每 60 分钟测一次，夜间低峰自动休眠省成本）；
  3. **固定时间点模式（`fixed_times`）**：每天在指定时刻执行（例如 `["09:00", "14:00", "20:00"]`）。
- **并发与防尖峰**：Worker Pool 限制最大并发数（默认 4），每次定时调度叠加 `0~60s` 随机 jitter；
- **手动触发**：管理后台支持对单个上游或整条企业线路一键「立即探测」，便于排障和验证修复。

### 5.5 「排除汇总」与「真正下架上游」的边界
- **监测侧排除（一期默认，`excluded_from_public = true`）**：只改 `sub2-hub` 自身数据库中的标记，表示“人工确认该上游异常并已排除出对外企业线路评分”，**绝不直接修改 `sub2api-postgres`**，也不擅动线上转发流量。
- **真正下架线上上游（Phase 3 可选联动）**：严禁直接 `UPDATE sub2api-postgres`（会绕过内存/Redis 缓存与审计日志）。真正下架必须走正规 API：
  - **路径 A（推荐，从 `new-api` 侧切流）**：调用 `new-api` 管理接口（`/api/channel` 禁用/降权，或 `/api/route-lines` 切走线路），缓存同步生效；
  - **路径 B（从 `sub2api` 侧停调度）**：调用 `sub2api` Admin API（如 `PUT /api/v1/admin/groups/:id` 置为 `inactive`，或 `POST /api/v1/admin/accounts/:id/schedulable` 暂停账号调度）。

---

## 6. 数据库表设计（PostgreSQL `sub2_hub` 库）

复用线上 `postgres:15` 容器，独立创建 `sub2_hub` 库。第一期核心表共 7 张：

### 6.1 `sub2_sources`（对接的 `sub2api` 实例源）
| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `id` | `BIGSERIAL PK` | 主键 |
| `name` | `VARCHAR(100)` | 实例名称（如 `prod-sub2api`） |
| `base_url` | `VARCHAR(255)` | 内网地址（如 `http://sub2-bridge:8080`） |
| `admin_api_key_enc` | `TEXT` | AES-256-GCM 加密存储的受限只读 Admin Key |
| `readonly_pg_dsn_enc` | `TEXT` | 可选：Phase 2 连接 `sub2api-postgres` 的只读 DSN（加密） |
| `enabled` | `BOOLEAN` | 是否启用 |
| `last_synced_at` | `TIMESTAMPTZ` | 最近同步分组时间 |
| `created_at` / `updated_at` | `TIMESTAMPTZ` | 时间戳 |

### 6.2 `upstream_targets`（对内观测对象：`sub2api` 分组）
| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `id` | `BIGSERIAL PK` | 主键 |
| `source_id` | `BIGINT` | 关联 `sub2_sources.id` |
| `sub2_group_id` | `BIGINT` | `sub2api` 中的分组 ID（联合唯一索引 `source_id, sub2_group_id`） |
| `group_name` | `VARCHAR(120)` | 同步来的分组名称 |
| `display_alias` | `VARCHAR(120)` | 管理员自定义备注名 |
| `platform` | `VARCHAR(50)` | 平台（一期筛选 `openai`） |
| `probe_api_key_enc` | `TEXT` | 用于向该分组发探测请求的加密 API Key |
| `api_mode` | `VARCHAR(32)` | 默认探测协议：`responses` / `chat_completions` |
| `enabled` | `BOOLEAN` | 是否开启探测 |
| `isolated` | `BOOLEAN` | 人工/自动隔离标记（隔离后不参与对外企业线路扣分） |
| `newapi_channel_ids` | `JSONB` | **预留字段**：关联的 `new-api` 渠道 ID 列表（供 Phase 3 联动） |
| `last_status` | `VARCHAR(32)` | 最新防抖状态缓存：`healthy` / `degraded` / `suspected_degraded` / `offline` |
| `last_score` | `NUMERIC(5,2)` | 最新综合分缓存 |
| `last_probed_at` | `TIMESTAMPTZ` | 最近探测时间 |

### 6.3 `virtual_lines`（对外展示线路，如「OpenAI 企业专线」）
| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `id` | `BIGSERIAL PK` | 主键 |
| `slug` | `VARCHAR(64) UNIQUE` | URL 唯一标识（如 `openai-enterprise`） |
| `name` | `VARCHAR(120)` | 对外展示名称（如 `OpenAI 企业线路`） |
| `description` | `TEXT` | 线路简述（面向用户展示） |
| `display_order` | `INT` | 前端展示排序 |
| `visible_to_public` | `BOOLEAN` | 是否在 `new-api` 嵌入页可见 |
| `healthy_weight_threshold` | `NUMERIC(4,2)` | 满血判定健康权重阈值（默认 `0.70`） |
| `healthy_score_threshold` | `NUMERIC(5,2)` | 满血判定分数阈值（默认 `85.00`） |
| `newapi_route_line_id` | `BIGINT` | **预留字段**：关联 `new-api` 的 `route_line_id` |

### 6.4 `virtual_line_bindings`（展示线路 ↔ 上游分组映射）
| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `id` | `BIGSERIAL PK` | 主键 |
| `virtual_line_id` | `BIGINT` | 关联 `virtual_lines.id` |
| `upstream_target_id` | `BIGINT` | 关联 `upstream_targets.id`（联合唯一） |
| `weight` | `INT` | 聚合权重（默认 `100`） |
| `role` | `VARCHAR(16)` | `primary` / `backup` |
| `include_in_public` | `BOOLEAN` | 是否计入对外聚合 |

### 6.5 `probe_tasks`（按「上游 + 模型」维度的探测任务配置）
| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `id` | `BIGSERIAL PK` | 主键 |
| `upstream_target_id` | `BIGINT` | 关联 `upstream_targets.id` |
| `model` | `VARCHAR(120)` | 探测模型名（如 `gpt-5.4`、`gpt-5.3-codex`） |
| `api_mode` | `VARCHAR(32)` | `responses` / `chat_completions` |
| `reasoning_effort` | `VARCHAR(16)` | 空 / `low` / `medium` / `high` |
| `min_reasoning_tokens` | `INT` | 开启推理时的最小思考 token 红线（默认 `20`） |
| `enabled_suites` | `JSONB` | 启用的探测集，如 `["meta","candy_logic","tool_call"]` |
| `interval_seconds` | `INT` | 探测周期（默认 `1800`，即 30 分钟） |
| `timeout_seconds` | `INT` | 单次请求超时（默认 `60`） |
| `enabled` | `BOOLEAN` | 开关 |
| `next_run_at` | `TIMESTAMPTZ` | 下次调度时间（带索引） |

### 6.6 `probe_runs`（单次探测明细记录，建议保留 30 天）
| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `id` | `BIGSERIAL PK` | 主键 |
| `task_id` | `BIGINT` | 关联 `probe_tasks.id` |
| `upstream_target_id` | `BIGINT` | 冗余字段便于按上游查询 |
| `model` | `VARCHAR(120)` | 请求模型 |
| `response_model` | `VARCHAR(120)` | 上游实际回传模型 |
| `verdict` | `VARCHAR(24)` | `pass` / `warn` / `degraded` / `infra_error` |
| `total_score` | `NUMERIC(5,2)` | 总分 `0–100` |
| `meta_score` | `NUMERIC(5,2)` | 元数据与思考链得分 |
| `logic_score` | `NUMERIC(5,2)` | 动态糖果/约束推理得分 |
| `tool_score` | `NUMERIC(5,2)` | Tool Calling 得分 |
| `latency_score` | `NUMERIC(5,2)` | 延迟稳定性得分 |
| `reasoning_tokens` | `INT` | 实际返回思考 token 数 |
| `input_tokens` / `output_tokens` | `INT` | token 消耗（便于统计监控成本） |
| `ttft_ms` / `total_ms` | `INT` | 首字耗时 / 总耗时 |
| `http_status` | `INT` | HTTP 状态码 |
| `red_flags` | `JSONB` | 触发的红线原因列表（如 `["reasoning_tokens_zero","model_mismatch"]`） |
| `detail_snapshot` | `JSONB` | 题目参数、期望值、模型输出与判分依据（仅管理员可见） |
| `created_at` | `TIMESTAMPTZ` | 探测时间（建索引 `(upstream_target_id, model, created_at DESC)`） |

### 6.7 `probe_hourly_rollups`（小时级聚合表，长期保留）
- 维度：`(bucket_hour, upstream_target_id, model)` 联合唯一；
- 指标：`run_count`, `pass_count`, `warn_count`, `degraded_count`, `infra_error_count`, `avg_score`, `avg_ttft_ms`, `avg_reasoning_tokens`, `model_match_rate`；
- 用途：前端嵌入页的 24h / 7d / 30d 时间轴绿条与趋势图直接查此表，毫秒级响应。

---

## 7. API 与安全嵌入协议（对接 `new-api`）

### 7.1 `sub2-hub` 路由划分
1. **对外嵌入页 API（`/api/embed/v1/*`）** — 校验短时 `embed_token`：
   - `GET /api/embed/v1/lines`：获取所有可见「对外企业线路」的聚合状态、分模型质量分、四维能力指标与 24h/7d 时间轴（严格脱敏）
   - `GET /api/embed/v1/lines/:slug/timeline?range=24h|7d`：指定线路的详细时间窗口聚合数据
2. **管理员后台 API（`/api/admin/v1/*`）** — 校验管理员 JWT（独立登录，或从 `new-api` 管理员角色签发的管理态 session）：
   - `/sources`：`sub2api` 连接配置、连通性测试、一键同步分组
   - `/targets`：上游分组列表、配置探测 Key、隔离/恢复开关、手动触发探测
   - `/virtual-lines`：对外企业线路 CRUD 与绑定上游权重管理
   - `/tasks`：探测任务配置（模型、`api_mode`、`reasoning_effort`、周期）
   - `/runs`：单次探测历史、原始快照详情排查
3. **服务间内部联动 API（`/api/internal/v1/*`）** — 校验 `X-Internal-Signature`（供 Phase 3 与 `new-api` 双向联动）：
   - `GET /api/internal/v1/quality/summary`：返回所有线路及上游的实时质量状态

### 7.2 `new-api` iframe 安全嵌入方案
不透传用户的 `new-api` 主登录 JWT，采用独立的 **HMAC-SHA256 短时 `embed_token`**：

1. **`new-api` 与 `sub2-hub` 共享环境变量**：`SUB2_HUB_EMBED_SECRET`（32 字节以上高熵随机串）；
2. **签发流程**：
   - 用户在 `new-api` 打开侧边栏「线路质量」页；
   - `new-api` 前端请求自身接口 `GET /api/sub2-hub/embed-url`；
   - `new-api` 后端用当前登录用户信息生成 10 分钟有效的 payload：`base64url({"uid":123,"role":"user","exp":...,"nonce":"..."}) + "." + hmac_sha256`；
   - 返回拼装好的 URL：`https://<sub2-hub域名>/embed/line-quality?embed_token=<TOKEN>&theme=light&lang=zh&ui_mode=embedded`。
3. **体验无缝同步**：
   - `new-api` 在切换亮/暗模式或语言时，通过 `iframe.contentWindow.postMessage({ type: 'sub2hub:theme', theme })` 实时同步给 `sub2-hub`；
   - `sub2-hub` 响应头设置 `Content-Security-Policy: frame-ancestors 'self' https://<你的new-api域名>`，防止被第三方恶意嵌套。

### 7.3 `new-api` 侧最小改动清单（仅 3 处）
1. **配置**：新增环境变量 `SUB2_HUB_URL`、`SUB2_HUB_EMBED_SECRET`（或后台系统设置项）；
2. **后端**：新增 1 个极薄接口 `GET /api/sub2-hub/embed-url`（仅负责 HMAC 签发 URL）；
3. **前端**：在 `web/default` 侧边栏新增「线路质量」菜单与 1 个通用 `iframe` 容器页，自动透传当前主题与语言。

---

## 8. 代码仓库目录规划

前后端一体单仓库，生产构建将前端静态产物打包进 Go 二进制（`embed.FS`），最终产出**单个轻量 Docker 镜像**，运维极简：

```text
sub2-hub/
├── cmd/
│   └── server/
│       └── main.go                  # 服务入口、调度器与 HTTP Server 生命周期
├── internal/
│   ├── config/                      # 环境变量、加密密钥、端口配置
│   ├── model/                       # GORM 实体定义与自动迁移
│   ├── crypto/                      # AES-256-GCM 凭据加密、HMAC embed_token 校验
│   ├── sub2client/                  # sub2api Admin API 客户端 & 网关 HTTP 客户端
│   ├── probe/                       # 降智探测引擎
│   │   ├── runner.go                # 探测编排、状态机防抖与小时级 Rollup 更新
│   │   ├── scheduler.go             # 定时任务调度器 + Worker Pool
│   │   └── openai/
│   │       ├── client.go            # /v1/responses 与 /v1/chat/completions 调用器
│   │       ├── meta_check.go        # 模型一致性与 reasoning_tokens 校验
│   │       ├── candy_generator.go   # 动态参数化糖果/约束推理题生成器与判分器
│   │       └── tool_check.go        # Tool Calling / Strict Schema 探测与判分
│   ├── aggregator/                  # 对外企业线路双层聚合算法与脱敏输出
│   ├── handler/                     # Gin 路由：embed / admin / internal
│   └── middleware/                  # Auth、CORS、CSP frame-ancestors
├── web/                             # React 19 + TS + Tailwind + shadcn/ui (Bun + Rsbuild)
│   └── src/
│       ├── pages/embed/             # /embed/line-quality（嵌入版企业线路汇总看板）
│       └── pages/admin/             # 独立管理后台（上游透视、线路绑定、探测明细）
├── docs/
│   └── DESIGN.md                    # 本文档
├── Dockerfile                       # 多阶段构建（Bun build + Go build → distroless/alpine）
└── docker-compose.example.yml       # 接入 /opt/new-api-plus 现有网络的示例编排
```

---

## 9. 生产环境部署与初始化（融入 `/opt/new-api-plus`）

### 9.1 在现有 `postgres` 容器中创建独立库（一次性）
```bash
docker exec -it postgres psql -U postgres -c "CREATE DATABASE sub2_hub;"
```

### 9.2 在 `sub2api` 后台准备凭证（一次性）
1. 在 `sub2api` 管理后台「系统设置 → 安全 → 管理员访问密钥」创建一枚**受限只读密钥**：
   - 分组权限：`groups.list.read`、`groups.capacity.read`、`groups.models.read`
   - 账户权限：`accounts.read`、`accounts.stats.read`
   - 来源 IP 可限制为 Docker 内网网段
2. 在 `sub2api` 中为每个需要监控的 OpenAI 分组创建一枚专用探测 API Key（可设极小日限额，专用于定时评测）。

### 9.3 容器编排要点
- `sub2-hub` 容器加入现有 `new-api` 与 `sub2-bridge` 所在的 Docker 网络；
- 关键环境变量：
  - `DATABASE_URL=postgres://<user>:<pass>@postgres:5432/sub2_hub?sslmode=disable`
  - `ENCRYPTION_KEY=<32字节hex，用于加密存储sub2api密钥>`
  - `EMBED_SECRET=<与new-api一致的HMAC密钥>`
  - `ADMIN_PASSWORD=<管理后台初始密码>`
  - `ALLOWED_FRAME_ANCESTORS=https://<你的new-api域名>`
- Nginx 反代暴露独立子域名（如 `hub.<你的域名>`）或路径前缀给 `new-api` 的 iframe 访问，内网 `/api/internal/*` 禁止公网访问。

---

## 10. 第一期（MVP）开发里程碑

| 里程碑 | 内容 | 验收标准 |
| --- | --- | --- |
| **M1：工程骨架与基础层** | 初始化 Go 后端 + React 前端 + GORM 建表 + 加密/鉴权模块 | 服务启动成功，自动迁移 `sub2_hub` 表结构，健康检查通过 |
| **M2：`sub2api` 接入层** | 对接 `GET /api/v1/admin/groups/all` 同步分组 + 上游管理 CRUD | 管理后台可一键同步出 `sub2api` 的 OpenAI 分组并绑定探测 Key |
| **M3：OpenAI 四维探测引擎** | 实现 `responses`/`chat_completions` 双协议 + 动态糖果题 + Tool Call + 思考链校验 + 防抖调度器 | 手动/定时探测跑通，落库得分与详情快照，能准确识别关闭思考链或模型替换 |
| **M4：双层聚合 + 前后台页面** | 完成企业线路绑定与聚合算法、管理员明细页、`/embed/line-quality` 脱敏看板 | 管理员能看单上游细节；普通嵌入页只看企业线路汇总绿条与能力指标，支持亮/暗主题 |
| **M5：`new-api` 嵌入集成与打包** | 在 `new-api` 加 `embed-url` 签发接口与侧边栏页面 + Dockerfile 与部署说明 | 登录 `new-api` 直接在侧边栏无感打开企业线路质量看板，镜像构建可一键部署 |
