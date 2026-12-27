import { listConnections } from "../../control-plane/connections";
import { activeMcpSessionIds } from "../../app/http";

const noStore = { "cache-control": "no-store" };

/** GET /api/mcp/connections?page=&pageSize=&active=1&query= : MCP client connection history. */
export async function handleConnectionsApi(request: Request, url: URL): Promise<Response | null> {
  if (url.pathname !== "/api/mcp/connections") return null;
  if (request.method !== "GET") return Response.json({ error: "Method not allowed" }, { status: 405, headers: noStore });
  const params = url.searchParams;
  const result = listConnections(
    {
      page: Number(params.get("page") ?? 1) || 1,
      pageSize: Number(params.get("pageSize") ?? 50) || 50,
      active: params.get("active") === "1" ? true : undefined,
      query: params.get("query")?.trim().slice(0, 100) || undefined,
    },
    activeMcpSessionIds(),
  );
  return Response.json(result, { headers: noStore });
}
