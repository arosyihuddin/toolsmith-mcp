import { config } from "../../lib/config";
import { TOOLSMITH_VERSION } from "../../lib/version";
import { getSystemInfo } from "../system/info";
import { listApprovals } from "../approval";
import { countToolCallsToday, listToolCallLogPage, listToolCallLogs } from "../../control-plane/logs";
import { getDashboardTools } from "./tools";

export async function handleOverviewApi(request: Request, url: URL): Promise<Response | null> {
  if (url.pathname === "/api/logs" && request.method === "GET") {
    // Paged form (page, pageSize, status, q) used by Toolsmith Console; the
    // older ?limit= form returns the newest calls only and keeps working.
    if (url.searchParams.has("page")) {
      return Response.json(
        listToolCallLogPage({
          page: Number(url.searchParams.get("page")),
          pageSize: Number(url.searchParams.get("pageSize") ?? "50"),
          status: url.searchParams.get("status") ?? undefined,
          query: url.searchParams.get("q") ?? undefined,
        }),
        { headers: { "cache-control": "no-store" } },
      );
    }
    const rawLimit = Number(url.searchParams.get("limit") ?? "100");
    const limit = Number.isFinite(rawLimit) ? rawLimit : 100;
    return Response.json(
      { logs: listToolCallLogs(limit) },
      { headers: { "cache-control": "no-store" } },
    );
  }
  if (url.pathname === "/api/dashboard") {
    const [system, tools] = await Promise.all([
      getSystemInfo(),
      getDashboardTools(),
    ]);
    const toolRiskCounts = Object.fromEntries(
      ["low", "medium", "high", "isolated"].map((risk) => [
        risk,
        tools.filter((tool) => tool.risk === risk).length,
      ]),
    );
    return Response.json(
      {
        host: {
          system,
          service: {
            version: TOOLSMITH_VERSION,
            transport: config.transport,
            httpHost: config.httpHost,
            httpPort: config.httpPort,
            httpPath: config.httpPath,
          },
        },
        toolCount: tools.length,
        toolRiskCounts,
        toolCallsToday: countToolCallsToday(),
        approvalCount: listApprovals().filter(
          (approval) => approval.status === "pending",
        ).length,
      },
      { headers: { "cache-control": "no-store" } },
    );
  }
  return null;
}
