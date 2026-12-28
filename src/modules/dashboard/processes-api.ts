import { getMemoryBreakdown, getProcessSnapshots, stopCommandScope, stopDetachedProcess, stopManagedProcess } from "../process";
export async function handleProcessesApi(request: Request, url: URL): Promise<Response | null> {
 if (url.pathname === "/api/processes" && request.method === "GET") return Response.json({ processes: await getProcessSnapshots(), scope: "toolsmith-managed" }, { headers: { "cache-control": "no-store" } });
 if (url.pathname === "/api/processes/memory" && request.method === "GET") return Response.json(await getMemoryBreakdown(), { headers: { "cache-control": "no-store" } });
 if (url.pathname === "/api/processes/leftovers/stop" && request.method === "POST") {
  let body: { pid?: unknown; scope?: unknown };
  try { body = await request.json() as typeof body; } catch { return Response.json({ error: "Invalid JSON body" }, { status: 400 }); }
  const result = typeof body.scope === "string" ? await stopCommandScope(body.scope) : typeof body.pid === "number" ? await stopDetachedProcess(body.pid) : { ok: false as const, reason: "invalid" as const };
  if (!result.ok) return Response.json({ error: result.reason === "not_found" ? "Process not found" : result.reason === "not_detached" ? "Only detached leftovers can be stopped here" : "Give a pid or a toolsmith-cmd scope" , code: result.reason }, { status: result.reason === "not_found" ? 404 : result.reason === "not_detached" ? 409 : 400 });
  return Response.json({ stopped: true, forced: result.forced });
 }
 const match = url.pathname.match(/^\/api\/processes\/([^/]+)$/);
 if (match && request.method === "DELETE") {
  try { const result = await stopManagedProcess(decodeURIComponent(match[1])); if (!result.ok) return Response.json({ error: result.reason === "not_found" ? "Process not found" : "Process cannot be stopped" }, { status: result.reason === "not_found" ? 404 : 409 }); return Response.json({ stopped: true, process: result.process }); }
  catch (error) { return Response.json({ error: error instanceof Error ? error.message : "Unable to stop process" }, { status: 500 }); }
 }
 return null;
}
