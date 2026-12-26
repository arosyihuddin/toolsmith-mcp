import { proxyRemoteDesktopView, resetRemoteDesktopProxyCache, VIEW_PREFIX } from "../remote-desktop/proxy";
import { tailRemoteControl, tailRemoteStatus, TailRemoteError } from "../remote-desktop/tailremote";

const noStore = { "cache-control": "no-store" };

/**
 * GET  /api/remote-desktop          host status (no secrets)
 * POST /api/remote-desktop/start    start the TailRemote host
 * POST /api/remote-desktop/stop     stop it
 * ANY  /api/remote-desktop/view/... the viewer, proxied (see proxy.ts)
 */
export async function handleRemoteDesktopApi(request: Request, url: URL): Promise<Response | null> {
  if (url.pathname === VIEW_PREFIX || url.pathname.startsWith(VIEW_PREFIX + "/")) {
    return proxyRemoteDesktopView(request, url);
  }
  if (url.pathname === "/api/remote-desktop") {
    if (request.method !== "GET") return Response.json({ error: "Method not allowed" }, { status: 405 });
    return Response.json({ remoteDesktop: await tailRemoteStatus(), viewPath: VIEW_PREFIX + "/" }, { headers: noStore });
  }
  const action = /^\/api\/remote-desktop\/(start|stop)$/.exec(url.pathname);
  if (action) {
    if (request.method !== "POST") return Response.json({ error: "Method not allowed" }, { status: 405 });
    try {
      resetRemoteDesktopProxyCache();
      const remoteDesktop = await tailRemoteControl(action[1] as "start" | "stop");
      return Response.json({ remoteDesktop }, { headers: noStore });
    } catch (error) {
      const status = error instanceof TailRemoteError ? error.status : 502;
      return Response.json({ error: error instanceof Error ? error.message : String(error) }, { status, headers: noStore });
    }
  }
  return null;
}
