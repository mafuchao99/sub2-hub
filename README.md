# sub2-hub

面向 `sub2api` + `new-api` 体系的独立防降智监测与可观测性增强平台（Go + React 单镜像 Docker 部署）。

> **核心定位**：零修改 `sub2api` 源码（不影响官方在线更新），零写入 `sub2api` / `new-api` 业务库，零干扰原本线路计费；专注验证 OpenAI 旗舰上游是否出现**偷换小模型、阉割思考链、推理能力下降或静态图作弊**。

---

## 核心特性

### 1. 去探活，专注「满血智商」双维防降智核验
连通性与响应延迟由 `new-api` 的「性能健康」独立承接，`sub2-hub` 100% 聚焦于模型智能质量证明：

- **糖果答题（动态多步约束推理）**
  - 内置 3 套高区分度多步整数状态转移模板（奇偶分支、取余互换、比例重平衡），每次探测使用加密随机数生成全新人名、初始值与阈值，由 Go 本地当场算出精确标准答案。
  - 彻底防缓存与背题；严格校验整数 JSON（拒绝小数截断与多余键）、响应模型指纹（防静默降级 `mini/nano`）以及 `reasoning_tokens` 基线。
- **熊猫创作（随机命题 SVG + 独立视觉裁判，方案 A）**
  - 避开容易被上游关键词劫持的网红测试题，默认以「大熊猫」为主角（后台可随时自定义主题），每次随机组合**场景 + 彩色配饰 + 随身道具 + 光影氛围**，要求同一旗舰模型编写自包含的 `<svg>` 矢量动画代码。
  - **两层验收**：第 1 层由 Go 做严格 XML Token 白名单重建（剥离 `<script>`、事件属性、`@import` 与一切外链资源）与矢量复杂度审核；第 2 层由容器内 `resvg` 渲染为 PNG，送交**独立官方视觉裁判模型**核验是否同时画出主角、场景与两项随机细节。
  - 前端 **「创作样本室」** 在 `sandbox=""` + 严格 CSP 的隔离画布中展示近期 3 份作品，让用户肉眼直观确认线路未降智。

### 2. 三层架构与精细成本控制
```text
对外「企业线路」（脱敏聚合汇总，适配单线路单模型主视觉）
   └── sub2api 分组策略（统一配旗舰模型、时间段、独立低频熊猫周期与自动过滤规则）
         └── 组内单个上游渠道（独立开关：关闭 = 0 Token 消耗；监测侧可排除出汇总）
```

- **默认安全控费**：新同步进来的上游渠道默认关闭探测（`new_channel_policy: "manual"`），由管理员按需手动开启；自动跳过 `sub2api` 中处于过期、429 限流冷却、过载保护或暂停调度状态的账号。
- **灵活调度策略**：支持固定间隔、指定活跃时间段（支持跨午夜窗口，非法配置 fail-closed）、每日固定时间点；熊猫创作支持独立低频调度（如每 2–6 小时）。

### 3. 严格的线上计费与数据隔离
- **只读连 `sub2api-postgres`**：连接池上限 3、强制会话级 `default_transaction_read_only = on` + `statement_timeout = 5000ms`，仅在 4 张表（`groups` / `account_groups` / `accounts` / `proxies`）执行 `SELECT`。
- **绝不落库复制明文 `api_key`**：同步阶段仅拉取 `base_url` 域名与 `model_mapping`；探测时在内存实时读取凭证并点对点直连上游，完全绕开 `sub2api` 和 `new-api` 转发计费链路，默认拦截内网网关域名防止回环计费。
- **独立数据库与最小权限账号**：复用现有 `postgres` 容器新建独立库 `sub2_hub` 与专用账号 `sub2_hub_app`，敏感配置（只读 DSN、视觉裁判 Key）使用 AES-256-GCM 加密存储。

---

## 技术栈

- **后端**：Go 1.25+ · Gin · GORM v2 · pgx/v5 · `resvg 0.44.0`（SVG→PNG）
- **前端**：React 19 · TypeScript · Tailwind CSS v4 · Rsbuild · Recharts（编译产物通过 `go:embed` 打进单 Go 二进制）
- **数据库**：PostgreSQL 15+（生产）/ SQLite（本地开发与测试）

---

## 快速 Docker 部署

### 1. 初始化独立数据库与 `sub2api` 只读账号

> 以下脚本中的 `CHANGE_ME_*` 密码请务必先替换为高强度随机密码，切勿提交到仓库。

```bash
# 1) 在现有 postgres 容器创建独立库 sub2_hub 与最小权限账号 sub2_hub_app
docker exec -i postgres psql -U postgres < deploy/init-sub2-hub.sql

# 2) 在 sub2api-postgres 容器创建严格只读账号 sub2_hub_ro（仅限 4 张表 SELECT）
docker exec -i sub2api-postgres psql -U postgres -d sub2api < deploy/init-sub2api-readonly.sql
```

### 2. 配置环境变量并启动

```bash
# 查看现有容器所在的 Docker 网络名（例如 new-api-plus_default）
docker inspect new-api --format '{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}'

# 复制环境变量模板并修改全部 CHANGE_ME 项
cp .env.example .env
vim .env

# 构建并启动（包含前端构建、resvg 编译与 Go 单二进制打包）
docker compose up -d --build
```

### 3. 后台首次初始化
1. 访问 `https://你的域名/admin`，输入 `.env` 中的 `ADMIN_TOKEN` 登录；
2. 进入 **「Sub2 只读源 & 视觉裁判」**：
   - 保存 `sub2api-postgres` 只读连接串（例如 `postgres://sub2_hub_ro:你的密码@sub2api-postgres:5432/sub2api?sslmode=disable`），点击 **同步分组与上游渠道**；
   - 填写独立的官方视觉裁判配置（如 `gpt-4.1-mini` / `gemini-2.5-flash`）并开启方案 A 验图；
3. 进入 **「分组与上游渠道」**：设置监测的旗舰模型、时间段、过滤规则，并拨开需要探测的渠道开关；
4. 进入 **「企业线路聚合」**：新建对外展示的企业线路（如 `OpenAI 企业专线`），绑定对应分组并开启公开展示。

---

## 嵌入到 `new-api`（iframe）

- **纯净嵌入 URL**：
  ```text
  https://你的sub2-hub域名/?ui_mode=embedded&theme=light
  ```
  （支持 `theme=dark` 及通过 `window.postMessage({ type: 'sub2hub:theme', theme: 'dark' })` 动态同步亮暗主题）
- **短时 HMAC 鉴权（生产推荐）**：
  - 将 `.env` 中 `REQUIRE_EMBED_TOKEN=true` 并配置与 `new-api` 共享的 `EMBED_SECRET`；
  - 由 `new-api` 后端签发短时 `embed_token`（`<base64url({"uid":1,"role":"user","exp":...})>.<base64url(hmac_sha256)>`），前端通过 `X-Embed-Token` 请求头传递给 `/api/public/lines`。
  - 若希望作为无需登录的公开线路质量页，可将 `REQUIRE_EMBED_TOKEN=false`。

---

## 本地开发与测试

```bash
# 前端开发（内置可交互演示数据，端口 5178）
cd web
bun install
bun run dev

# 后端单元测试与静态检查
cd backend
go vet ./...
go test -count=1 -v ./...

# 本地开发模式启动 Go 服务（允许使用 SQLite 与开发默认密钥）
DEV_MODE=true go run ./cmd/server
```

---

## 目录结构

```text
sub2-hub/
├── Dockerfile                # 多阶段构建（Bun + Rust resvg + Go + Alpine CJK）
├── docker-compose.yml        # 生产 Compose 配置（复用现有 PG 与 Docker 网络）
├── .env.example              # 生产环境变量模板
├── deploy/
│   ├── init-sub2-hub.sql         # 创建 sub2_hub 独立库与最小权限账号
│   └── init-sub2api-readonly.sql # 创建 sub2api-postgres 严格只读账号
├── docs/
│   └── DESIGN.md             # 完整架构设计文档
├── backend/                  # Go 后端源码与单测
└── web/                      # React 19 + TypeScript 前端源码
```
