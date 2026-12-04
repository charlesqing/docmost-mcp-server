import { createRequire } from "node:module";

// Single source of truth for the server version: package.json. Keeps the MCP
// handshake version, the User-Agent and any future banners in sync without
// hand-editing literals that drift on every release.
const require = createRequire(import.meta.url);
const pkg = require("../package.json") as { version?: string };

export const PACKAGE_VERSION = pkg.version ?? "0.0.0";
