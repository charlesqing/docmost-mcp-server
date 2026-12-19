# Go 重写方案：docmost-mcp-server

> 状态：**已完成**（2026-12-19）。Go 版在 `go-rewrite` 分支实现并通过 106 项测试与真机冒烟，v0.2.0 重构后已成为仓库根目录的唯一实现，TypeScript 版已移除（保留在 git 历史）。
> 基线：当前 TypeScript 版本 v0.1.2，生产代码 5843 行，58 工具 / 6 prompts / 2 resources。

## 0. 为什么选 Go 而不是 Rust

| 维度 | Go | Rust |
|---|---|---|
| 部署形态 | 静态单二进制，零运行时依赖 | 静态单二进制，零运行时依赖 |
| 开发效率 | 高，迭代快 | 低，所有权/生命周期心智负担重 |
| 并发模型 | goroutine，天然适合会话与 TTL 管理 | async/await，性能强但写法繁琐 |
| 标准库覆盖 | net/http、encoding/json、crypto/subtle、filepath 全覆盖 | 需 tokio/serde/reqwest 等 crate |
| 性能上限 | 够用（I/O 密集型瓶颈在网络） | 极致，但本项目用不上 |
| 交叉编译 | GOOS/GOARCH 一条命令 | 需 target + linker 配置 |
| MCP SDK | mark3labs/mcp-go 成熟 | 官方 rmcp 较新 |

本项目是 **I/O 密集型的 API 适配网关**（58 工具几乎全是调用 Docmost REST API），Rust 的零成本抽象与内存安全优势发挥不出来，反而付出陡峭学习曲线与慢编译。Go 是"够快 + 好维护 + 部署简单"的最优解。

## 1. 目标目录结构

```
docmost-mcp-go/
├── cmd/docmost-mcp/main.go          # 入口：读配置、装配 server、按 transport 启动
├── internal/
│   ├── config/config.go             # 环境变量解析（对应 config.ts 251 行）
│   ├── core/
│   │   ├── client.go                # HTTP 客户端：登录/会话/超时/缓存（client.ts 698 行）
│   │   └── docmost.go               # DocmostClient 类型 + 请求原语
│   ├── tools/
│   │   ├── registry.go              # 注册中心，统一 hint wrap
│   │   ├── pages.go                 # Pages 21 个
│   │   ├── spaces.go                # Spaces 12 个（含回收站 2 个）
│   │   ├── comments.go              # Comments 5 个
│   │   ├── search.go                # Search/people 8 个
│   │   ├── files.go                 # Files/labels/access 9 个
│   │   └── favorites.go             # Favorites 3 个
│   ├── prompts/prompts.go           # 6 prompts + 2 resources
│   ├── transport/
│   │   ├── stdio.go                 # stdio 传输
│   │   └── http.go                  # Streamable HTTP（http.ts 293 行）
│   ├── safety/safety.go             # safety.ts 125 行，零依赖
│   ├── util/
│   │   ├── pm.go                    # ProseMirror→Markdown、outline（util.ts 818 行主体）
│   │   ├── json.go                  # asItems/pick/Json helpers
│   │   └── pool.go                  # 并发池
│   └── version/version.go           # go:embed 或 ldflags 注入版本
├── go.mod / go.sum
├── Makefile                         # build / test / cross 多平台
└── .goreleaser.yml                   # 一条命令出 Windows/Linux/macOS 二进制
```

分层原则：`core` 不感知 `transport`；`tools` 只依赖 `core` 接口；所有跨层调用走接口，便于单测注入 mock（对应现有 `stubClient`）。依赖只向下流动，无环。

## 2. TS → Go 文件映射

| TS 文件 | 行数 | Go 目标 | 说明 |
|---|---|---|---|
| `index.ts` | 31 | `cmd/docmost-mcp/main.go` | 入口装配 |
| `server.ts` | 23 | `internal/tools/registry.go` | MCP server 构造 |
| `config.ts` | 251 | `internal/config/config.go` | 环境变量 + 严格布尔解析 |
| `client.ts` | 698 | `internal/core/client.go` + `docmost.go` | 登录、超时、slug 缓存、分页 |
| `tools.ts` | 1640 | 拆成 `tools/` 下 6 个文件 | 按类目物理拆分 |
| `admin.ts` | 194 | 并入 `spaces.go` / `search.go` | 8 工具按功能归位 |
| `http.ts` | 293 | `transport/http.go` | 会话/TTL/Bearer/Host allowlist |
| `util.ts` | 818 | `util/pm.go` + `json.go` + `pool.go` | PM→MD 是迁移难点 |
| `safety.ts` | 125 | `safety/safety.go` | 标准库可直接实现 |
| `prompts.ts` | 212 | `prompts/prompts.go` | 6 prompts + 2 resources |
| `errors.ts` / `version.ts` | 33 | `errors.go` / `version/version.go` | — |

## 3. 工具映射表（58 个）

| Go 文件 | 工具数 | 工具名 |
|---|---|---|
| `tools/pages.go` | 21 | search_pages, get_page, create_page, update_page, edit_page, list_pages, list_child_pages, copy_page_to_space, move_page, move_page_to_space, delete_page, restore_page, list_trash, get_page_history, get_history_version, get_page_tree, get_breadcrumbs, get_backlinks, get_backlinks_count, export_page, duplicate_page |
| `tools/spaces.go` | 12 | list_spaces, get_space, create_space, update_space, delete_space, export_space, check_space_health, archive_space, unarchive_space, set_space_homepage, restore_space, list_trashed_spaces |
| `tools/comments.go` | 5 | get_comments, create_comment, update_comment, resolve_comment, delete_comment |
| `tools/search.go` | 8 | search_attachments, search_suggest, get_current_user, get_workspace_info, list_workspace_members, get_my_profile, update_my_profile, get_my_recent_pages |
| `tools/files.go` | 9 | upload_attachment, get_attachment_info, list_page_labels, add_page_labels, remove_page_label, list_space_members, add_space_members, remove_space_member, update_space_member_role |
| `tools/favorites.go` | 3 | list_favorites, add_favorite, remove_favorite |

> `admin.ts` 的 8 个工具在 README 分类里已计入 Pages / Spaces / Search 各组，Go 侧按功能归位（回收站 → `spaces.go`，profile → `search.go`），不单独建 admin 包以免重复计数——这是相对 TS 分包的优化点。

`prompts.go`：6 prompts（summarize_page, summarize_space, answer_from_wiki, whats_new, draft_page, tidy_page）+ 2 resources（docmost://guide/usage, docmost://guide/toolsets）。

## 4. 关键实现要点（决定成败的 4 处）

### ① safety 零依赖

全部用标准库：

- constant-time token 比较 → `crypto/subtle.ConstantTimeCompare`
- 路径逃逸防护 → `filepath.Abs` + `filepath.Rel` + `os.Lstat` 判 symlink
- untrusted 转义 → `strings.NewReplacer` + `html.EscapeString`
- 写回校验 → re-read 后 `bytes.Equal`

### ② PM→Markdown（util.ts 818 行主体）

最大迁移风险。Go 无现成库，需自己实现递归遍历 `map[string]any` 的 ProseMirror 节点树。建议单独包 + 用现有 101 个测试用例中的 PM fixture 做逐例对照，保证 outline offset 与 loss 检测一致。

### ③ Streamable HTTP

`net/http` + `mark3labs/mcp-go` 的 streamable http server。会话管理（50 cap、30min TTL、mcp-session-id、DELETE /mcp）、4MiB `MaxBytesReader`、Bearer、Host allowlist 全部手写中间件，约 300 行可控。

### ④ 版本单一来源

`go:embed ../../package.json` 或 `ldflags -X main.version`，避免 TS 版本硬编码残留。

依赖清单（极简）：`mark3labs/mcp-go`（SDK）+ 标准库。**零其他第三方依赖**，正是"免依赖部署"的核心。

## 5. 迁移顺序（每阶段可独立验证）

1. **骨架 + config + client** — go.mod 立起来，client 用 httptest 打桩，跑通登录/超时/缓存
2. **util/pm.go** — 用现有 PM fixture 逐例对齐 Markdown 输出和 outline
3. **tools 注册中心 + pages.go** — 先迁 21 个页面工具，跑通端到端读/写
4. **其余 tools + prompts** — 按类目补齐至 58
5. **transport** — stdio 先通，再 Streamable HTTP + 会话
6. **safety** — 标准库实现，逐条对照现有 safety 测试
7. **交叉编译 + goreleaser** — 一条命令出多平台二进制

## 6. 交付标准

- 工具/prompt/resource 数量与 TS 版一致（58 / 6 / 2）
- 现有 101 个单测的语义等价覆盖（至少覆盖 PM→MD、safety、config 三类）
- Streamable HTTP 通过 `scripts/http-e2e.mjs` 的 22 项探针
- `go build` 产出单二进制，`GOOS/GOARCH` 交叉编译 Windows/Linux/macOS 成功
- 运行时版本号单一来源，无硬编码残留

运行方式（未来）：`make build` → 单二进制；`./docmost-mcp` 默认 stdio，`DOCMOST_TRANSPORT=http` 启 HTTP。

## 7. 已知取舍

- **PM→Markdown 是唯一需要手写算法的部分**，也是工期主要变量。
- Go 版的 JSON 处理不如 TS 的 `any` 灵活，会多用 `map[string]any` 类型断言；建议定义关键结构体的 typed 模型降低出错率。
- 上游 Docmost 的 block-aware 编辑走 WebSocket 协作协议，Go 版与 TS 版一样仍用 REST 全文档写入，不追踪该能力。

---

*本方案基于对 v0.1.2 源码的静态核对（工具名、行数、模块边界均为实际值），未落地任何 Go 代码。*
