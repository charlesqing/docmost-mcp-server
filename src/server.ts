import { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { DocmostClient } from "./client.js";
import type { DocmostConfig } from "./config.js";
import { registerTools } from "./tools.js";
import { registerPromptsAndResources } from "./prompts.js";
import { PACKAGE_VERSION } from "./version.js";

export { PACKAGE_VERSION };

/**
 * Build an isolated MCP server. Each Streamable HTTP session calls this once,
 * so a session gets its own DocmostClient (JWT cache, version probe, write gate).
 */
export function createServer(config: DocmostConfig): McpServer {
  const client = new DocmostClient(config);
  const server = new McpServer({
    name: "docmost-mcp-server",
    version: PACKAGE_VERSION,
  });
  registerTools(server, client, config.toolsets);
  registerPromptsAndResources(server);
  return server;
}
