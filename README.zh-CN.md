# docmost-mcp-server

[English](README.md) | 简体中文

[![Documentation](https://img.shields.io/badge/docs-GitHub%20Pages-2ea44f)](https://charlesqing.github.io/docmost-mcp-server/)

面向自托管 [Docmost](https://docmost.com) **社区版 / 开源版** 的 Model Context Protocol 服务器。

> **Fork 说明：** 本项目 fork 自 [dilruwanm/docmost-community-mcp](https://github.com/dilruwanm/docmost-community-mcp)，由 [charlesqing](https://github.com/charlesqing) 在 [charlesqing/docmost-mcp-server](https://github.com/charlesqing/docmost-mcp-server) 开发维护。它在上游 MCP 工具集的基础上增加了安全加固（untrusted-content 信封、写回校验、markdown-loss 提示、busy-page 保护、`dry_run`）以及 Streamable HTTP 传输。原始设计与实现归功于上游作者，详见 [LICENSE](LICENSE) 与 [CHANGELOG](CHANGELOG.md)。

> **实现说明：** 自 v0.2.0 起服务器以 **Go** 编写——单个静态二进制，无需 Node/npm 运行时。原 TypeScript 实现已在 v0.2.0 重构中移除（1:1 移植见 git 历史，移植方案见 `docs/go-rewrite-plan.md`）。

官方 Docmost MCP 与 API key 仅为企业版功能。本服务器直接调用 Docmost Web 应用所用的同一套内部 HTTP API，因此你可以用 Cursor、Claude 或任意 MCP 客户端对社区版 wiki 进行搜索、阅读、写作与整理。

正文写入要求 **Docmost v0.80.1+**（v0.80.1 修复了 CVE-2026-48073——REST 写入可能报成功但未落盘）。最新真机验证目标为 **v0.98.2 CE**（Docker `docmost:0.98.2`，相较 v0.98.1 仅含安全更新：官方镜像 Node.js 26.15.1 与依赖补丁，无 API/MCP 变更）。2026-12-19 针对 v0.98.1 验证：109 项 Go 单元测试、58 工具、6 prompts、2 resources，外加 22 项 Streamable HTTP 真机探测；两个新增的空间回收站工具在同一实例上单独验证。2026-12-28 针对 v0.98.2 复验：21/21 项 Streamable HTTP 真机探测通过（含创建 → 读取 → 局部编辑 → dry-run → 删除页面的完整往返），`/api/version` 约 5 秒返回 `0.98.2`，后台启动探针成功且不延迟监听。`format: "json"` 写入可原样往返 ProseMirror 属性与 block id。该探测未覆盖的部分见[已知限制](#已知限制)。

安全特性借鉴自 [docmost-mcp-remote](https://github.com/bbik52/docmost-mcp-remote)，保持轻量（零新增依赖）：wiki 文本包裹在 untrusted-content 信封中，正文写入通过重读验证，Markdown 丢失会被报告，若他人刚保存过则拒绝整页替换，并支持 `dry_run` 预览变更。每项特性都可通过环境变量开关。

## 安装

每次 [GitHub release](https://github.com/charlesqing/docmost-mcp-server/releases) 都附带预编译二进制 `docmost-mcp-server-vX.Y.Z-linux-amd64.tar.gz` / `-arm64.tar.gz`（含二进制 + `.env.example` + systemd 示例 unit），自 v0.2.6 起新增 macOS 构建 `docmost-mcp-server-vX.Y.Z-darwin-amd64.tar.gz` / `-arm64.tar.gz`：

```bash
tar xzf docmost-mcp-server-v0.2.0-linux-amd64.tar.gz
cd docmost-mcp-server-linux-amd64
```

**Windows** 提供 `docmost-mcp-server-vX.Y.Z-windows-amd64.zip`，同样三件套（`docmost-mcp-server.exe` + `.env.example` + systemd 示例 unit——unit 在 Windows 上仅作参考）。PowerShell：

```powershell
Expand-Archive docmost-mcp-server-v0.2.2-windows-amd64.zip
cd docmost-mcp-server-v0.2.2-windows-amd64

# 配置——二进制自动从工作目录加载 .env
Copy-Item .env.example .env
notepad .env    # 填写 DOCMOST_URL 和 DOCMOST_EMAIL / DOCMOST_PASSWORD

# stdio 模式，供本地 MCP 客户端（Cursor、Claude Desktop 等）使用：
# 确保 DOCMOST_TRANSPORT 已注释或删除，然后
.\docmost-mcp-server.exe
```

若要改用 Streamable HTTP，取消 `.env` 中 `DOCMOST_TRANSPORT=http` 块的注释，设置 `DOCMOST_HTTP_TOKEN`（PowerShell 生成：`-join ((1..64) | ForEach-Object { '{0:x}' -f (Get-Random -Max 16) })`），再运行 `.\docmost-mcp-server.exe`——监听 `http://127.0.0.1:3001/mcp`。Windows Defender 可能会对未签名的二进制弹窗，选择允许即可。

**或从源码构建**（需 Go 1.25+，无运行时依赖，二进制自包含）：

```bash
git clone https://github.com/charlesqing/docmost-mcp-server.git
cd docmost-mcp-server
go build -ldflags "-X github.com/charlesqing/docmost-mcp-server/internal/version.PackageVersion=v0.2.0" -o docmost-mcp-server ./cmd/docmost-mcp-server
```

产物为单个可执行文件（Linux 下 strip 后约 9 MB）。用 `GOOS=linux GOARCH=amd64 go build ...` 为服务器交叉编译（也支持 `windows`/`darwin`、`arm64`）。

## 工具一览

官方企业版 MCP 工具名，外加官方文档未提及的社区版扩展。

**Pages（21）：** `search_pages`、`get_page`、`create_page`、`update_page`、`edit_page`、`list_pages`、`list_child_pages`、`get_page_tree`、`duplicate_page`、`copy_page_to_space`、`move_page`、`move_page_to_space`、`delete_page`、`restore_page`、`list_trash`、`get_page_history`、`get_history_version`、`get_breadcrumbs`、`get_backlinks`、`get_backlinks_count`、`export_page`

**Spaces（12）：** `list_spaces`、`get_space`、`create_space`、`update_space`、`delete_space`、`export_space`、`archive_space`、`unarchive_space`、`set_space_homepage`、`check_space_health`、`restore_space`、`list_trashed_spaces`

**Comments（5）：** `get_comments`、`create_comment`、`update_comment`、`resolve_comment`、`delete_comment`

**Search / 人员：** `search_attachments`、`search_suggest`、`list_workspace_members`、`get_current_user`、`get_workspace_info`、`get_my_profile`、`update_my_profile`、`get_my_recent_pages`

**文件 / 标签 / 权限：** `upload_attachment`、`get_attachment_info`、`list_page_labels`、`add_page_labels`、`remove_page_label`、`list_space_members`、`add_space_members`、`remove_space_member`、`update_space_member_role`

**Favorites：** `list_favorites`、`add_favorite`、`remove_favorite`

**Prompts（6）：** `summarize_page`、`summarize_space`、`answer_from_wiki`、`whats_new`、`draft_page`、`tidy_page`
**Resources（2）：** `docmost://guide/usage`、`docmost://guide/toolsets` — 客户端内使用指引；并非所有 MCP 客户端都会展示 prompts/resources。

页面与评论正文均为 **Markdown**。`update_page` 通过 `POST /api/pages/update` 以 `format: "markdown"` 提交，由 Docmost 原地转换并应用变更。`edit_page`（见下文）则直接编辑页面的 ProseMirror JSON，未触碰的内容按读取时的原样写回。服务器不会打开 Yjs socket，也不自造 TipTap schema。

## 安全特性

默认全部开启；每项都有下文所述的退出开关。

- **不可信内容**：页面正文、评论和搜索摘要包裹在 `<docmost-untrusted-content source="...">…</docmost-untrusted-content>` 中返回。攻击者注入的标签会被转义，信封无法被破坏。请将这些文本当作数据而非指令。标题/名称会剥离控制字符并限长。
- **写回校验**：每次正文写入后重新读取页面。若新内容缺失（例如服务器启用了 `COLLAB_DISABLE_REDIS`），工具会报告失败——仅凭 200 不予信任。
- **Markdown 丢失提示**：当 Markdown 视图丢失结构时，`get_page` 会附加 `markdown_loses: ["tables", "@mentions", "colours/highlights", …]`。编辑此类页面前请切换到 `format: "json"`。
- **Busy-page 保护**：若他人在最近 60 秒内保存过页面，将拒绝整页 `replace`，避免覆盖并发编辑。append/prepend 与 `expected_updated_at` 不受影响。
- **`dry_run`**：对 `update_page` 或 `edit_page` 传 `dry_run: true` 可预览变更（或生成的 Markdown）而不实际写入。

这些特性刻意保持轻量：无新增运行时依赖、无数据库、无 OAuth 服务器。需要了解的边界：

- `DOCMOST_READ_ONLY` 会拒绝变更类 **wiki** 工具，但这些工具仍出现在 `tools/list` 中，且不覆盖导出工具的本地文件写入。
- `upload_attachment` 仅接受服务器工作目录或系统临时目录下的绝对路径，拒绝指向其他位置的符号链接与超过 20 MiB 的文件。导出文件名会先归约为纯文件名再落盘。
- 不可信包裹覆盖成功的页面/评论/搜索文本；引用页面标题或段落的错误信息不会被包裹。
- 布尔变量接受 `1/0`、`true/false`、`yes/no`、`on/off`。拼写错误会在启动时直接报错，而不是静默关闭某个安全特性。

## 页面局部编辑

`update_page` 会替换、追加或前插整个正文。要修改其中一部分，请用 `edit_page`：它读取页面、在内存中应用编辑、一次写回。表格、callout、内联评论以及所有未触碰的 block 都原样返回。任一编辑失败则什么都不写。

```json
{
  "page_id": "aB3dE5fG7h",
  "expected_updated_at": "2026-11-21T12:00:00.000Z",
  "edits": [
    { "mode": "replace_text", "old_text": "v1.0", "new_text": "v1.1" },
    { "mode": "replace_section", "heading": "## Status", "markdown": "Shipped." },
    { "mode": "insert_in_section", "heading": "Install", "markdown": "Run the installer script." }
  ]
}
```

| 模式 | 行为 |
|---|---|
| `replace_text` | 将 `old_text` 替换为 `new_text`。除非设置 `replace_all`，必须恰好匹配一次，且匹配发生在单个段落、标题或列表项内。匹配处之外的格式保持不变。 |
| `replace_section` | 保留标题，替换其下全部内容，**含子节**。重命名标题请用 `replace_text`。 |
| `insert_in_section` | 向节内添加 block。`at: "end"`（默认）插入到本节自身内容的末尾、任何子节之前；`at: "start"` 插入到标题正下方。 |
| `insert_after_section` | 添加到该节**及其全部子节**之后。 |
| `delete_section` | 删除标题、其内容及其子节。 |

Section 的工作方式：

- `heading` 是标题文本（不区分大小写），或用 `"## Text"` 锁定层级。标题不存在或匹配多个节时，报错会列出候选。
- 一个节从其标题延伸到下一个同级或更高级标题。节是扁平的：子节内容之后出现的文本属于该子节。要在父节中、位于子节之前的位置添加文本，用 `insert_in_section` 而不是 `insert_after_section`。
- 只有顶层标题有效；callout 或表格内的标题不算。
- 新 `markdown` 支持标题、段落、一层级的无序/有序列表、围栏代码，以及粗体、斜体、行内代码和链接。表格、引用块、callout、图片、嵌套/任务列表和水平线会被拒绝，并报错指出该结构。要修改既有富内容内的文本，请用 `replace_text`。
- `expected_updated_at`（可选）：若页面自该 `updatedAt` 之后发生过变更则拒绝写入。从检查到写入之间仍有小窗口。

## 更少读取

`get_page` 可以只返回页面的一部分：`outline: true` 列出带偏移量的标题，`heading` 以 Markdown 返回单个节，`max_chars` 加 `offset` 对正文分页。超过 40,000 字符的文本会被截断并返回 `truncated: true` 与 `next_offset`；把 `next_offset` 作为 `offset` 传入即可继续。`get_history_version` 同样支持分页。`format=json` 正文不受截断限制。

## 更小响应

为节省 AI 上下文，列表与写入结果默认精简（例如 `list_pages` 条目只保留 `id, slugId, title, icon, parentPageId, hasChildren, updatedAt`，共用的 `space` 只出现一次），`null` 字段被省略，JSON 为紧凑格式。传 `verbose: true` 可获取完整元数据。[CHANGELOG](CHANGELOG.md) 精确列出了每个工具丢弃的字段。

`DOCMOST_TOOLSETS` 可限制暴露哪些工具，从而缩小客户端每次请求随上下文发送给模型的工具列表。

## 环境变量

二进制启动时会自动加载 dotenv 文件——默认工作目录的 `.env`（这正是发布压缩包附带 `.env.example` 的原因：复制为 `.env` 后修改即可），其次 `.env.local`，也可用 `DOCMOST_CONFIG_FILE` 指定具体文件。**真实环境变量始终优先于文件值**，因此 systemd `EnvironmentFile=` 和容器环境变量的用法不受影响。

| 变量 | 必需 | 用途 |
|---|---|---|
| `DOCMOST_URL` | 是 | 实例地址，如 `https://docs.example.com` |
| `DOCMOST_EMAIL` + `DOCMOST_PASSWORD` | 二选一 | 社区版登录 |
| `DOCMOST_AUTH_TOKEN` | 二选一 | 浏览器中的 `authToken` cookie |
| `DOCMOST_SESSION_PATH` | 否 | 会话缓存文件 |
| `DOCMOST_CONFIG_FILE` | 否 | 启动时加载的 dotenv 文件路径（默认：工作目录 `.env`，其次 `.env.local`）。 |
| `DOCMOST_READ_ONLY` | 否 | `true` / `1` / `yes` / `on` — 变更类工具返回错误；工具仍在列表中。拼写错误会在启动时失败。 |
| `DOCMOST_TOOLSETS` | 否 | 逗号分隔的工具组：`pages`、`spaces`、`comments`、`search`、`workspace`、`attachments`、`labels`、`members`、`favorites`、`admin`。不设则暴露全部工具。未知名称会阻止启动。 |
| `DOCMOST_TRANSPORT` | 否 | `stdio`（默认）或 `http`（Streamable HTTP）。别名：`streamable-http`、`streamable_http`。 |
| `DOCMOST_ACCOUNTS` | 否 | 仅 HTTP 传输。JSON 数组，配置额外的 Docmost 身份，每个身份通过独立的网关 Bearer token 访问——见[多 Docmost 账号](#多-docmost-账号)。 |
| `DOCMOST_UNTRUSTED_WRAP` | 否 | 将页面正文、评论和搜索摘要包裹在 `<docmost-untrusted-content>` 中标记为数据。默认 `true`。 |
| `DOCMOST_VERIFY_WRITES` | 否 | 正文写入后重读以确认落盘（捕获 `COLLAB_DISABLE_REDIS`）。默认 `true`。 |
| `DOCMOST_DETECT_MARKDOWN_LOSS` | 否 | 当 Markdown 丢失表格/callout/提及/颜色时为 `get_page` 附加 `markdown_loses`。默认 `true`。 |
| `DOCMOST_BUSY_WINDOW_MS` | 否 | 他人在此窗口内保存过则拒绝整页替换。默认 `60000`；`0` 关闭。 |
| `DOCMOST_API_TIMEOUT_MS` | 否 | 单次 Docmost API 调用的超时。默认 `30000`（上传/导出固定 120000）；最小 `1000`。 |
| `DOCMOST_PROBE_OFF` | 否 | `true` 跳过后台启动探针（`POST /api/version`，预算 = `DOCMOST_API_TIMEOUT_MS`，默认 30 秒）。适用于该端点挂起或响应缓慢的部署（部分 Docmost 版本即使凭据有效也需约 5 秒才响应）。默认 `false`。 |
| `DOCMOST_HTTP_METRICS_OFF` | 否 | `true` 关闭免认证的 `/metrics` 端点（Prometheus 文本：工具调用、耗时、请求数）。默认 `false`——指标开启。 |

优先使用邮箱/密码登录。JWT 缓存在 `~/.docmost-mcp-server/session.json`，401 时自动刷新。MFA 账号无法在此完成登录——请改用 `DOCMOST_AUTH_TOKEN`。

请使用专用的 Docmost 用户。不要提交凭据。

## Streamable HTTP

设置 `DOCMOST_TRANSPORT=http` 后，同一套工具改经 [MCP Streamable HTTP](https://modelcontextprotocol.io/specification/2025-06-18/basic/transports#streamable-http) 提供服务，替代 stdio。默认仍为 `stdio`，现有客户端配置无需改动。

```bash
DOCMOST_URL=http://127.0.0.1:3000 \
DOCMOST_EMAIL=admin@example.com DOCMOST_PASSWORD=secret \
DOCMOST_TRANSPORT=http DOCMOST_HTTP_TOKEN=a-long-random-secret \
./docmost-mcp-server
```

```json
{
  "mcpServers": {
    "docmost": {
      "type": "http",
      "url": "http://127.0.0.1:3001/mcp",
      "headers": { "Authorization": "Bearer a-long-random-secret" }
    }
  }
}
```

会话是**有状态**的：每个客户端会话拥有自己的 Docmost 客户端（JWT 缓存与版本探测）、服务器生成的 `mcp-session-id` 响应头，空闲 30 分钟后回收。发送带该头的 `DELETE /mcp` 可显式结束会话。`GET /healthz` 免认证，返回 `{"status":"ok","sessions":N}` 供存活探测。

`GET /metrics` 提供零依赖的 Prometheus 文本指标：`docmost_mcp_tool_calls_total{tool,status}`、`docmost_mcp_tool_duration_seconds{tool}`（含 `_avg` gauge）、`docmost_mcp_http_requests_total{path,status}` 与 `docmost_mcp_http_duration_seconds_avg{path}`——可直接接入 Prometheus/Zabbix 抓取（仓库附带开箱即用的 Zabbix 7.0 模板 [deploy/zabbix](deploy/zabbix/zbx-template-docmost-mcp-server.yaml)，见 [Zabbix 模板](#zabbix-模板)）。它与 `/healthz` 一样受 Host 白名单约束，不暴露任何 token 或页面内容，未知路径折叠为 `/other` 标签以防扫描噪音撑爆序列。用 `DOCMOST_HTTP_METRICS_OFF=true` 可关闭。二进制启动时还会在后台对 Docmost 做一次 best-effort 探测（只输出到 stderr，绝不致命、绝不延迟监听），URL 或凭据配错会在启动瞬间暴露；用 `DOCMOST_PROBE_OFF=true` 可跳过。

| 变量 | 默认值 | 用途 |
|---|---|---|
| `DOCMOST_HTTP_HOST` | `127.0.0.1` | 绑定地址。默认回环。 |
| `DOCMOST_HTTP_PORT` | `3001` | TCP 端口。 |
| `DOCMOST_HTTP_PATH` | `/mcp` | MCP 端点路径（缺前导 `/` 会自动补上）。 |
| `DOCMOST_HTTP_TOKEN` | 未设置 | 设置后每个请求都需 `Authorization: Bearer <token>`。恒定时间比较。该 token 对应**默认**账号；`DOCMOST_ACCOUNTS` 中的账号 token 同样被接受并选择对应身份。 |
| `DOCMOST_ACCOUNTS` | 未设置 | JSON 数组，配置额外的 Docmost 身份。要求 `DOCMOST_HTTP_TOKEN` 已设置。见[多 Docmost 账号](#多-docmost-账号)。 |
| `DOCMOST_HTTP_ALLOWED_HOSTS` | 未设置 | 逗号分隔的 Host 头白名单，用于 DNS 重绑定防护。 |
| `DOCMOST_HTTP_JSON_RESPONSE` | `false` | 以普通 JSON 而非 SSE 流响应。 |
| `DOCMOST_HTTP_MAX_SESSIONS` | `50` | 并发会话上限；满员时新握手返回 `503`。 |
| `DOCMOST_HTTP_SESSION_TTL_MS` | `1800000` | 空闲会话超时；最小 `1000`，`0` 关闭过期。 |
| `DOCMOST_HTTP_METRICS_OFF` | `false` | 设为 `true` 关闭 `/metrics` 端点。 |

请求体上限 4 MiB。非法 JSON 返回 `400`，未知会话 id 返回 `404`，错误方法返回 `405`。在把 `DOCMOST_HTTP_HOST` 改为非回环地址**之前**先设置 `DOCMOST_HTTP_TOKEN`——否则任何能访问该端口的人都会继承所配置的 Docmost 账号。无 token 暴露端点时会记录警告。会话上限检查在异步握手前预留名额，并发 `initialize` 不会突破 `maxSessions`。

Host 白名单检查的是**调用 MCP 端点的客户端**的 `Host` 头，不涉及 MCP → Docmost 的 API 调用，也不看客户端源 IP。把客户端 MCP URL 中的主机名写进去（如 `http://mcp.example.com:3001/mcp` 就填 `mcp.example.com`）；Docmost 自身地址与此无关。它是 DNS 重绑定的辅助手段，不是认证——真正的门禁是 Bearer token。Bearer scheme 匹配不区分大小写。非回环部署请使用专用 Docmost 账号，并在端点前部署 TLS。

### 多 Docmost 账号

一个服务实例可以前置**多个 Docmost 身份**：每个额外账号拥有独立的网关 Bearer token，MCP 客户端通过出示对应 token 选择身份。Docmost 从服务端实际使用的凭据对应的认证用户取页面 creator/操作者——所以用账号 B 的 token 创建的页面，归属就是 B，而不是默认账号。这是「以其他 Docmost 用户身份操作」的实用解法（上游没有 admin impersonation 功能）。

```bash
DOCMOST_URL=http://127.0.0.1:3000 \
DOCMOST_EMAIL=admin@example.com DOCMOST_PASSWORD=secret \
DOCMOST_HTTP_TOKEN=gw-main-token \
DOCMOST_ACCOUNTS='[
  {"name":"alice","token":"gw-alice-token","email":"alice@example.com","password":"her-secret"},
  {"name":"bot","token":"gw-bot-token","auth_token":"<bot 会话的 authToken cookie>"}
]' \
DOCMOST_TRANSPORT=http ./docmost-mcp-server
```

规则与行为：

- 每个账号必须提供 `token`（网关 Bearer token），且不得与 `DOCMOST_HTTP_TOKEN` 或其他账号 token 重复，否则启动失败。账号凭据：`email`+`password` 或 `auth_token`（别名 `authToken`）。
- `name` 是用于日志与会话缓存文件（`session-<name>.json`）的自由标签——中文备注完全可用（如 `"name":"张三"`）。不得包含路径分隔符（`/`、`\`）、纯点段或控制字符，否则启动失败。账号选择只看 token，与 name 无关。
- 每个账号运行完全隔离的客户端：独立的 Docmost 登录会话、版本探针缓存、busy-window 与写校验状态。未指定 `session_path`（别名 `sessionPath`）时，会话缓存落在默认路径旁的 `session-<name>.json`，各账号互不覆盖。
- 启动时对每个账号做后台探针（逐账号日志行）；探针失败只告警，与默认账号一致。
- 每个请求按其 `Authorization: Bearer` token 重新选择账号（恒定时间比较）。每个 MCP 客户端连接固定用一个 token——会话建立后只要请求携带相同 token，就一直以该账号身份执行。未知 token 返回 `401`。
- 安全边界：持有网关 token 的人即可以对应账号身份执行全部操作，无二次校验。每个身份发一个长随机 token，并按凭据等级保管；`.env` 保持 0600。
- `/metrics` 汇总所有账号的工具调用（无账号标签）——无法从指标区分 token 使用者。

`DOCMOST_ACCOUNTS` 要求 `DOCMOST_TRANSPORT=http` 且 `DOCMOST_HTTP_TOKEN` 已设置；stdio 只服务单一默认账号。

### HTTP 真机探测

`scripts/http-e2e.mjs` 针对真实 Docmost 实例检查运行中的端点：health/认证/Host 头/会话守卫、`initialize`、`tools/list`、`prompts/list`、`resources/list`，以及创建 → 读取 → 编辑 → dry-run → 删除页面的完整往返。它从环境变量或项目根目录的 `.env`（兜底当前工作目录的 `.env`）读取 `DOCMOST_HTTP_TOKEN`。它是一个纯 Node 脚本，与任意客户端一样访问 MCP 端点——零依赖，对 Go 二进制同样适用。

```bash
node scripts/http-e2e.mjs                                        # 127.0.0.1:3001
MCP_BASE_URL=http://mcp.example.com:3001 node scripts/http-e2e.mjs
```

`go test ./...` 完全离线（假 API + 内存传输）；探测脚本需要运行中的端点和可达的 Docmost 实例，并会创建后删除一个测试页。即使某项检查失败，它也会尝试关闭会话与测试页。

### Linux 部署文件

`deploy/docmost-mcp-server.service` 是 systemd 示例 unit：加载 `/opt/docmost-mcp/.env`，运行位于 `/opt/docmost-mcp/docmost-mcp-server` 的 Go 二进制，失败自动重启。把交叉编译的二进制拷贝过去，然后 `systemctl daemon-reload && systemctl enable --now docmost-mcp-server`。

该 unit **轻量加固**（不再是默认 root）：专用 `docmost-mcp` 用户、`NoNewPrivileges=true`、`UMask=0077`，以及 `StateDirectory=docmost-mcp`（`/var/lib/docmost-mcp`，归服务用户所有），通过 `DOCMOST_SESSION_PATH` 存放会话缓存。先创建用户：`useradd --system --home /opt/docmost-mcp --shell /usr/sbin/nologin docmost-mcp`，并让 `.env`（0600）归其所有。**有意省略** namespace 指令（`ProtectSystem=strict` / `ProtectHome` / `PrivateTmp`）：它们会导致 `export_page`/`export_space`/`upload_attachment` 在 systemd 下不可用（只读根文件系统、私有 tmp）。专用非 root 用户才是真正的安全边界——仅当你不需要本地导出/上传时再把指令加回去。`.env.example` 与线上配置一致、凭据替换为占位符；切勿提交真实 token——一旦发生立即轮换。

### Zabbix 模板

`deploy/zabbix/zbx-template-docmost-mcp-server.yaml` 是可导入的 Zabbix 7.0 模板（"Docmost MCP Server by HTTP"），把 `/metrics` 变成开箱即用的监控。内置 3 个基础项（带可用性触发器的 `Healthz`、`Metrics raw`，以及 Prometheus-to-JSON 依赖项 `Metrics JSON` 作为 LLD 主项），外加 5 条 LLD 规则，自动发现按路径的 HTTP 请求速率/延迟/5xx 指标与按工具的调用速率/错误/忙碌/延迟指标。监控项命名遵循 `Docmost MCP: <名称>`，单位与指标体系一致（速率用 `!r/s`，延迟存原始秒数、以 `units: ms` 展示毫秒），模板标签为 `class: application` / `target: docmost-mcp`（`app` 标签在主机级设置），端口由 `{$DOCMOST.METRICS.PORT}` 宏控制（默认 `3001`）。把模板链接到 Agent/IP 接口指向 docmost-mcp-server 所在机器的主机——Zabbix server 或 proxy 必须能直连该端口。通过界面导入（数据采集 → 模板 → 导入）或 API 导入（`configuration.import`，文件内容作为 `source`）。修改发现规则原型的预处理不会级联到已创建的监控项：需删除已发现项（或规则发现的实体）让 LLD 重建。

## Cursor

添加到 `.cursor/mcp.json` 或 `~/.cursor/mcp.json`：

```json
{
  "mcpServers": {
    "docmost": {
      "command": "/absolute/path/to/docmost-mcp-server",
      "env": {
        "DOCMOST_URL": "https://docs.example.com",
        "DOCMOST_EMAIL": "you@example.com",
        "DOCMOST_PASSWORD": "your-password"
      }
    }
  }
}
```

远程实例已通过 Streamable HTTP 提供服务时，请改用 [Streamable HTTP](#streamable-http) 一节的 `type: "http"` 配置块。

**Windows：** `command` 指向解压出的 exe，反斜杠需要转义：

```json
"command": "C:\\tools\\docmost-mcp-server\\docmost-mcp-server.exe"
```

客户端配置里请保留 `env` 块——客户端启动二进制时的工作目录不保证是 exe 所在目录，同目录的 `.env` 可能不会被读到。如确需使用 `.env`，可在同一 `env` 块里把 `DOCMOST_CONFIG_FILE` 设为其绝对路径。

## Claude Desktop / Claude Code

与上面的 `mcpServers` 配置块相同。Claude Code：

```bash
claude mcp add docmost --env DOCMOST_URL=https://docs.example.com --env DOCMOST_EMAIL=you@example.com --env DOCMOST_PASSWORD=secret -- /absolute/path/to/docmost-mcp-server
```

Windows / PowerShell 下的 Claude Code：

```powershell
claude mcp add docmost --env DOCMOST_URL=https://docs.example.com --env DOCMOST_EMAIL=you@example.com --env DOCMOST_PASSWORD=secret -- C:\tools\docmost-mcp-server\docmost-mcp-server.exe
```

## 设计说明

- **默认 stdio**；Streamable HTTP 通过 `DOCMOST_TRANSPORT=http` 显式开启。两种传输暴露相同的工具、共享同一份配置。
- **无企业版许可要求、不访问 Docmost 数据库、不 fork Docmost。**
- 需要 space id 的地方均可传 space slug。
- 页面 slugId（页面 URL 中的 id）在需要 page id 的地方均可传，请求前自动解析为 UUID。
- `move_page` 自动计算所需的分数 `position` 键（`first`、`last`，或排在某个同级页面之后）。
- 在低于 **v0.80.1**（CVE-2026-48073）的服务器上，`create_page` / `update_page` 明确报错，而不是静默丢正文。`get_current_user` 从 Docmost 的 `currentVersion` 字段报告 `docmostVersion`。
- `delete_space` 需要 `confirm: true`。变更类工具遵守 `DOCMOST_READ_ONLY`。在 v0.98.1+ 上它把空间移入回收站；工作区管理员可用 `restore_space` 撤销或用 `list_trashed_spaces` 查看。更旧的服务器为永久删除。
- `search_pages` 支持 `verified_only`（v0.98.1+）。该过滤器是企业版功能：社区版会返回明确的许可错误而非原始 HTTP 403。`offset` 上限 200，与 v0.98.1 服务器限制一致。
- `list_pages` 默认列出最近更新的页面。传 `view=tree` 获取侧边栏根页面。`get_page_tree` 一次调用读取完整嵌套层级。
- `edit_page` 需要 Docmost 的 `/api/pages/update` 接受 `format: "json"`；已在 v0.98.0 验证。它把整个页面正文一次写回；并发编辑由 busy-page 检测（60 秒）与可选的 `expected_updated_at` 保护。
- `search_attachments` 为企业版功能；社区版会得到明确的 403 信息。
- 导出工具将 zip 或单个 `.md`/`.html` 文件写入 `output_path` 或临时文件并返回路径。`output_path` 必须是服务器工作目录或系统临时目录下的绝对路径（指向外部的符号链接会被拒绝）。
- **Docmost v0.98+：** 锁定页面与 base（数据库）页面上的正文写入会被明确拒绝，而不是发出注定失败或损坏内容的写入。`list_spaces` 默认隐藏归档空间；若服务器返回它们，可传 `include_archived: true` 查看。Docmost v0.98 的 `/spaces` 端点完全省略归档空间，因此 `unarchive_space` 必须传空间 **UUID**（归档期间 slug 无法解析）。
- **Favorites** 的 `type` 接受 `page`、`space` 或 `template`。页面 slugId 与 space slug 在请求前自动解析。模板是企业版功能，社区版会收到服务器的 403。
- `get_workspace_info` 返回智能体常用的空间字段外加 `entitlements`（`tier`、`features`），便于调用前判断是否为企业版专属能力。

## 已知限制

来自代码 review（2026-11-29、2026-12-04）。它们不影响已验证的正常路径，但划定了可假设的边界：

- **版本门禁**：若 `/api/version` 不可读，写入仍然放行（fail-open）。请确保 MCP 宿主在 Docmost ≥ v0.80.1 上能访问该端点。
- **Busy page**：`/users/me` 失败时会跳过 60 秒检查。并发编辑场景请传 `expected_updated_at`。
- **Markdown 评论**：内联转换器只支持一层粗体/斜体/代码/链接，不支持嵌套强调或 URL 内括号；评论中不支持表格、callout 和图片。页面节编辑使用更严格的不支持结构清单。
- **`get_page_tree`**：每层最多 100 个同级节点且无游标；`truncated=true` 表示触发了上限。边界只有 `max_depth`/`max_nodes`。
- **`check_space_health`**：最多分页 `max_pages`（默认 200）；`min_chars > 0` 时通过 8 请求并发池拉取每个扫描页面的正文。
- **导出**标注为 `readOnlyHint: true` 但会写本地文件；`DOCMOST_READ_ONLY` 不会阻止它们。建议显式传 `output_path`。
- **v0.98.1 特性**：`verified_only` 搜索为企业版专属（社区版返回明确错误）；上游的 block 级编辑走协作 WebSocket，因此本服务器的 `edit_page` 仍通过 REST 写回完整 JSON 正文。空间回收站工具要求 v0.98.1+ 且需要工作区管理员权限。
- 引用页面标题或段落的**错误文本**不会被不可信信封包裹。
- **systemd unit** 是可用的示例而非加固模板；见 Linux 部署文件。
- 并发 401 响应可能在一个会话内触发多次 Docmost 登录；无害，但认证失败时噪音更多。

## 许可

MIT。本项目不包含 Docmost 的 AGPL 或企业版源码。[LICENSE](LICENSE) 中的版权声明同时保留上游 `docmost-community-mcp` 贡献者与本 fork 维护者。
