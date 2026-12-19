// Package version is the single source of truth for the server version.
// It is injected at build time via -ldflags "-X .../version.PackageVersion=x.y.z"
// so the MCP handshake, User-Agent and banners stay in sync (TS 版读 package.json，
// Go 版在构建期注入，同样避免手写字面量漂移)。
package version

var PackageVersion = "dev"
