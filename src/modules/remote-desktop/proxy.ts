/**
 * Reverse proxy for the TailRemote web viewer, so Toolsmith Console can
 * show it in an iframe on its own origin.
 *
 *   console /control/v1/instances/<id>/runtime/api/remote-desktop/view/...
 *     -> toolsmith-mcp /api/remote-desktop/view/...      (Bearer, like every /api)
 *       -> TailRemote Direct Network http://127.0.0.1:<port>/...
 *
 * - Authenticates to TailRemote server-side: the Direct Network pairing
 *   code from the CLI is exchanged once for a `tr_sess` session cookie
 *   (see tailremote.ts), added here; neither the code nor the cookie
 *   reaches the browser and TailRemote's Set-Cookie headers are dropped.
 * - TailRemote forbids framing (X-Frame-Options: DENY). The proxy allows
 *   framing by the same origin only (the console), keeping the
 *   clickjacking protection against every other site.
 * - The viewer uses root-absolute paths ("/api/...", "/display/<id>"). A
 *   small script injected at the top of index.html prefixes fetch, XHR and
 *   history URLs with the proxy base, and two location uses in the JS are
 *   rewritten. The files on disk and TailRemote itself are not changed.
 *
 * TailRemote is AGPL-3.0; this rewriting happens in transit only, and the
 * console links to TailRemote's source next to the viewer.
 */
import { directAuthCookie, forgetDirectToken, tailRemoteStatus, TailRemoteError, unsupportedVersionMessage } from "./tailremote";

export const VIEW_PREFIX = "/api/remote-desktop/view";
const BASE_HEADER = "x-toolsmith-base";
const FORWARD_REQUEST_HEADERS = [
  "accept", "accept-language", "content-type", "range", "if-none-match", "if-modified-since",
  "x-filename", "x-entry-type", "x-relative-path", "x-transfer-id", "x-destination", "x-destination-path",
];
const FORWARD_RESPONSE_HEADERS = [
  "content-type", "cache-control", "content-disposition", "etag", "last-modified",
  "accept-ranges", "content-range", "retry-after",
];

let directPort: { value: number; at: number } | null = null;
async function upstreamPort(): Promise<number> {
  if (directPort && Date.now() - directPort.at < 10_000) return directPort.value;
  const status = await tailRemoteStatus();
  if (!status.installed) throw new TailRemoteError("TailRemote belum terpasang di server ini.", 404);
  if (!status.supported) throw new TailRemoteError(unsupportedVersionMessage(status.version), 409);
  if (!status.running) throw new TailRemoteError("TailRemote host tidak berjalan.", 409);
  if (!status.direct.enabled || !status.direct.port) {
    throw new TailRemoteError("Direct Network TailRemote belum aktif. Jalankan: tailremote direct on", 409);
  }
  directPort = { value: status.direct.port, at: Date.now() };
  return status.direct.port;
}

/** Test hook. */
export function resetRemoteDesktopProxyCache() {
  directPort = null;
}

/** The public path the browser sees for the viewer root (no trailing slash). */
export function viewBase(request: Request): string {
  const supplied = request.headers.get(BASE_HEADER) ?? "";
  if (supplied && /^\/[A-Za-z0-9._~%\-\/]*$/.test(supplied) && supplied.endsWith(VIEW_PREFIX) &&
      !supplied.split("/").includes("..")) {
    return supplied;
  }
  return VIEW_PREFIX;
}

export function shimScript(base: string): string {
  const b = JSON.stringify(base).replace(/</g, "\\u003c");
  return "<script>(function(){var B=" + b + ";window.__tsBase=B;" +
    "function fix(u){if(typeof u!=='string'||u.charAt(0)!=='/'||u.charAt(1)==='/')return u;" +
    "if(u===B||u.indexOf(B+'/')===0||u.indexOf(B+'?')===0)return u;return B+u;}" +
    "window.__tsUrl=fix;" +
    "window.__tsPath=function(){var p=location.pathname;return p.indexOf(B)===0?(p.slice(B.length)||'/'):p;};" +
    "var f=window.fetch;if(f)window.fetch=function(i,o){if(typeof i==='string')i=fix(i);" +
    "else if(i instanceof URL&&i.origin===location.origin)i=new URL(fix(i.pathname)+i.search+i.hash,location.origin);" +
    "return f.call(this,i,o);};" +
    "var x=XMLHttpRequest.prototype.open;XMLHttpRequest.prototype.open=function(m,u){" +
    "var a=Array.prototype.slice.call(arguments);a[1]=fix(String(u));return x.apply(this,a);};" +
    "['pushState','replaceState'].forEach(function(k){var o=history[k];" +
    "history[k]=function(s,t,u){return o.call(this,s,t,typeof u==='string'?fix(u):u);};});" +
    "})();</script>";
}

/**
 * "Computer cursor" option. TailRemote's viewer draws its own cursor and asks
 * the host to hide the real one (showCursor: false on /api/offer and on each
 * display switch). Hyprland has one cursor for every output, so while a
 * session runs the host's cursor disappears from all monitors, which is wrong
 * when the phone is only a second screen and the host's own mouse is used.
 *
 * When the option is on, this script sends showCursor: true instead, and
 * window.__tsmSetShowCursor(on) changes it for the running session through
 * TailRemote's POST /api/sessions/<id>/stream. The choice comes from
 * window.__tsmShowCursor (set by the mobile app before the page loads) or from
 * localStorage "toolsmith.remoteShowCursor" (the console, same origin).
 * Runs after shimScript, so its fetch already prefixes the proxy base.
 */
export function cursorScript(): string {
  return "<script>(function(){var K='toolsmith.remoteShowCursor',on=false,sid=null;" +
    "try{on=window.__tsmShowCursor!==undefined?!!window.__tsmShowCursor:localStorage.getItem(K)==='1';}catch(e){}" +
    "var f=window.fetch;if(!f)return;" +
    "function path(i){try{return new URL(typeof i==='string'?i:i.url,location.href).pathname;}catch(e){return '';}}" +
    "window.fetch=function(i,o){var p=path(i),m=((o&&o.method)||'GET').toUpperCase();" +
    "var offer=m==='POST'&&/\\/api\\/offer$/.test(p),disp=m==='POST'&&/\\/api\\/sessions\\/[^/]+\\/display$/.test(p);" +
    "if((offer||disp)&&on&&o&&typeof o.body==='string'){try{var b=JSON.parse(o.body);b.showCursor=true;o=Object.assign({},o,{body:JSON.stringify(b)});}catch(e){}}" +
    "var r=f.call(this,i,o);" +
    "if(offer)r.then(function(res){return res.clone().json();}).then(function(j){if(j&&j.sessionID)sid=j.sessionID;}).catch(function(){});" +
    "return r;};" +
    "window.__tsmShowCursorOn=function(){return on;};" +
    "window.__tsmSetShowCursor=function(v){on=!!v;try{localStorage.setItem(K,on?'1':'0');}catch(e){}" +
    "if(!sid)return Promise.resolve(false);" +
    "return f.call(window,window.__tsUrl('/api/sessions/'+encodeURIComponent(sid)+'/stream'),{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({showCursor:on})})" +
    ".then(function(res){return res.ok;}).catch(function(){return false;});};" +
    "})();</script>";
}

export function rewriteHtml(html: string, base: string): string {
  const withLinks = html.replace(/(\s(?:href|src)=["'])\/(?!\/)/g, "$1" + base + "/");
  const shim = shimScript(base) + cursorScript();
  const head = /<head[^>]*>/i.exec(withLinks);
  if (head) return withLinks.slice(0, head.index + head[0].length) + shim + withLinks.slice(head.index + head[0].length);
  return shim + withLinks;
}

export function rewriteScript(js: string): string {
  return js
    .replace(/\blocation\.pathname\b/g, "window.__tsPath()")
    .replace(/\blocation\.assign\((['"`])\//g, "location.assign(window.__tsBase+$1/");
}

function frameHeaders(headers: Headers) {
  headers.set("x-frame-options", "SAMEORIGIN");
  headers.set("content-security-policy", "frame-ancestors 'self'");
  headers.set("referrer-policy", "no-referrer");
  headers.set("x-content-type-options", "nosniff");
}

function errorResponse(error: unknown): Response {
  const status = error instanceof TailRemoteError ? error.status : 502;
  const message = error instanceof Error ? error.message : String(error);
  const headers = new Headers({ "content-type": "application/json; charset=utf-8", "cache-control": "no-store" });
  frameHeaders(headers);
  return new Response(JSON.stringify({ error: message }), { status, headers });
}

export async function proxyRemoteDesktopView(request: Request, url: URL): Promise<Response> {
  const rest = url.pathname.slice(VIEW_PREFIX.length) || "/";
  if (!rest.startsWith("/") || rest.includes("\\") || /%2e|%5c/i.test(rest) || rest.split("/").includes("..")) {
    return errorResponse(new TailRemoteError("Path tidak valid.", 400));
  }
  const base = viewBase(request);
  let port: number;
  try {
    port = await upstreamPort();
  } catch (error) {
    return errorResponse(error);
  }
  const origin = `http://127.0.0.1:${port}`;
  const body = request.method === "GET" || request.method === "HEAD" ? undefined : await request.arrayBuffer();
  const send = async (fresh: boolean) => {
    const cookie = await directAuthCookie(origin, fresh);
    const headers = new Headers();
    for (const key of FORWARD_REQUEST_HEADERS) {
      const value = request.headers.get(key);
      if (value) headers.set(key, value);
    }
    headers.set("cookie", cookie);
    // TailRemote checks Origin on state-changing requests against its own address.
    if (request.method !== "GET" && request.method !== "HEAD") headers.set("origin", origin);
    const timeout = rest.startsWith("/api/files/") ? 10 * 60_000 : 60_000;
    return fetch(origin + rest + url.search, {
      method: request.method,
      headers,
      body,
      redirect: "manual",
      signal: AbortSignal.timeout(timeout),
    });
  };
  let upstream: Response;
  try {
    upstream = await send(false);
    if (upstream.status === 401) {
      // Pairing code rotated or session revoked since it was cached:
      // re-read the code and exchange it again once.
      forgetDirectToken();
      await upstream.body?.cancel();
      upstream = await send(true);
    }
  } catch (error) {
    resetRemoteDesktopProxyCache();
    return errorResponse(error instanceof TailRemoteError ? error : new TailRemoteError(
      "TailRemote tidak bisa dihubungi: " + (error instanceof Error ? error.message : String(error)), 502));
  }

  const headers = new Headers();
  for (const key of FORWARD_RESPONSE_HEADERS) {
    const value = upstream.headers.get(key);
    if (value) headers.set(key, value);
  }
  frameHeaders(headers);
  const location = upstream.headers.get("location");
  if (location) headers.set("location", location.startsWith("/") && !location.startsWith("//") ? base + location : base + "/");

  const type = (upstream.headers.get("content-type") ?? "").toLowerCase();
  if (request.method !== "HEAD" && upstream.status !== 204 && upstream.status !== 304) {
    if (type.includes("text/html")) {
      return new Response(rewriteHtml(await upstream.text(), base), { status: upstream.status, headers });
    }
    if (type.includes("javascript")) {
      return new Response(rewriteScript(await upstream.text()), { status: upstream.status, headers });
    }
  }
  return new Response(upstream.body, { status: upstream.status, headers });
}
