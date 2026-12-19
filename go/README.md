# docmost-mcp-server (Go)

Docmost MCP server 的 Go 实现，与 TypeScript 版（`src/`，v0.1.2）功能对等：
58 个工具、6 个 prompt、2 个 guide 资源、stdio + Streamable HTTP 双传输、
全部安全特性（untrusted-content 信封、写回校验、markdown_loses 检测、busy-page
保护、dry_run、恒时比较、路径逃逸防护）。

## 为什么用 Go

单个静态二进制，部署不需要 Node/npm。详见 `../docs/go-rewrite-plan.md`。

## 构建

```bash
cd go
go build -ldflags "-X github.com/charlesqing/docmost-mcp-server/go/internal/version.PackageVersion=v0.2.0" -o docmost-mcp ./cmd/docmost-mcp
```

产物是一个 ~13 MB 的独立可执行文件（Windows/Linux/macOS 交叉编译只需
`GOOS=linux GOARCH=amd64 go build ...`）。

## 运行

环境变量与 TS 版完全一致（`DOCMOST_URL`、`DOCMOST_EMAIL`/`DOCMOST_PASSWORD`
或 `DOCMOST_AUTH_TOKEN`、`DOCMOST_TOOLSETS`、`DOCMOST_READ_ONLY`、
`DOCMOST_TRANSPORT=http` + `DOCMOST_HTTP_*`、`DOCMOST_*` 安全开关）。

```bash
# stdio（默认，供 Claude/WorkBuddy 等 MCP 客户端拉起）
DOCMOST_URL=http://docmost:3000 DOCMOST_EMAIL=... DOCMOST_PASSWORD=... ./docmost-mcp

# Streamable HTTP
DOCMOST_URL=http://docmost:3000 DOCMOST_EMAIL=... DOCMOST_PASSWORD=... \
DOCMOST_TRANSPORT=http DOCMOST_HTTP_PORT=3001 DOCMOST_HTTP_TOKEN=... ./docmost-mcp
```

与 TS 版的两处已知差异：

- HTTP 会话并发上限（TS `DOCMOST_HTTP_MAX_SESSIONS=50`）暂未强制，空闲会话
  TTL（`DOCMOST_HTTP_SESSION_TTL_MS`）由 SDK 内置支持。
- MCP 注解（readOnlyHint 等）总是输出全部四个字段，TS 版只输出不同的。

## 测试

```bash
cd go
go test ./...
```

覆盖：环境配置解析、安全层（信封/逃逸/损耗检测/busy）、util 层 22 个
fixture（ProseMirror↔Markdown、outline、section 编辑）、core 客户端
（401 重试、状态保留、分页解析、版本门槛）、58 工具注册与只读门、
HTTP guard（Bearer/Host/JSON-RPC 错误）。
