# Agent 协作约定（sub2-hub）

## Git Commit 规范
- **所有 Git commit 提交信息必须使用中文撰写**，简洁清晰地描述本次改动内容。
- 推荐格式：`<类型>(<模块>): <中文改动说明>`，例如：
  - `feat(管理后台): 优化分组与企业线路交互体验`
  - `fix(同步): 过滤已在 sub2api 删除的分组与渠道`
  - `chore(文档): 新增 agent.md 协作约定`

## 项目结构
- `backend/`：Go 后端服务（Gin + GORM），只读同步 `sub2api-postgres` 元数据，执行糖果动态推理与熊猫 SVG 创作探测。
- `web/`：React 19 + TypeScript + Tailwind CSS v4 + Rsbuild 前端。
- `deploy/`：只读数据库初始化脚本与部署配置。

## 开发与样式约定
- **只读原则**：绝不对 `sub2api-postgres` 执行任何写入操作，不落库复制明文 `api_key`。
- **Tailwind CSS v4 约定**：自定义主题颜色必须通过 `web/src/index.css` 中的 `@theme inline` 声明，确保 `hover:`、暗色模式与透明度修饰符（如 `/65`）正常生效。
- **交互体验**：所有可点击控件（按钮、分段筛选 Tab、折叠栏、表格行等）必须具备明显的 `cursor: pointer`、悬停高亮与按压反馈。

## 提交前验证
- 后端：`cd backend && go test -count=1 ./... && go build ./cmd/server`
- 前端：`cd web && bun run typecheck && bun run build`
