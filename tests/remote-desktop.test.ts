import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { chmodSync, mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { handleRemoteDesktopApi } from "../src/modules/dashboard/remote-desktop-api";
import { cursorScript, resetRemoteDesktopProxyCache, rewriteHtml, rewriteScript, viewBase } from "../src/modules/remote-desktop/proxy";
import { compareVersions, isSupportedVersion, parseStatus, setTailRemoteBinary } from "../src/modules/remote-desktop/tailremote";
import { authorizeViewRequest, clearViewSessions, VIEW_COOKIE } from "../src/modules/remote-desktop/view-session";

const STATUS = (port: number, running = true, version = "2.5.1") => `TailRemote ${version} (linux/hyprland)
Status:     ${running ? "Running" : "Stopped"}
URL:        https://era.example.ts.net:7443
Direct:     enabled (port ${port})
Displays:   2
  - Lenovo L24i (1920x1080, 60Hz, primary)
  - Virtual (1280x720, 60Hz)
Sessions:   none
System:     CachyOS (kernel 7.3, x86_64, pkg=arch)
GPU/Enc:    renderD128=rw, encoder=sw_h264 (x264), codecs=H264, gbm=yes
`;

// TailRemote 2.6: the CLI prints a short pairing code; /T/<code> exchanges
// it for a tr_sess session cookie, which is what requests must carry.
let token = "KODE01";
let legacy = false;
const seen: { cookie: string | null; origin: string | null; path: string }[] = [];
let fake: ReturnType<typeof Bun.serve>;
let dir = "";
const BASE = "/control/v1/instances/inst1/runtime/api/remote-desktop/view";

beforeAll(() => {
  fake = Bun.serve({
    port: 0,
    fetch(req) {
      const url = new URL(req.url);
      const cookie = req.headers.get("cookie");
      seen.push({ cookie, origin: req.headers.get("origin"), path: url.pathname });
      if (url.pathname.startsWith("/T/")) {
        if (legacy || url.pathname !== "/T/" + token) return new Response("not found", { status: 404 });
        return new Response(null, { status: 302, headers: { location: "/", "set-cookie": `tr_sess=sess-${token}; Path=/; HttpOnly; SameSite=Strict` } });
      }
      const expected = legacy ? "tr_auth=" + token : "tr_sess=sess-" + token;
      if (cookie !== expected) return Response.json({ error: "Authentication required.", authRequired: true }, { status: 401 });
      if (req.method === "POST" && req.headers.get("origin") !== `http://127.0.0.1:${fake.port}`) {
        return Response.json({ error: "Open this action from TailRemote." }, { status: 403 });
      }
      const frame = { "x-frame-options": "DENY", "content-security-policy": "frame-ancestors 'none'", "set-cookie": "tr_sess=sess-" + token };
      if (url.pathname === "/") {
        return new Response('<!doctype html><html><head><link rel="stylesheet" href="/style.css" /><script type="module" src="/app.js"></script></head><body></body></html>',
          { headers: { "content-type": "text/html; charset=utf-8", ...frame } });
      }
      if (url.pathname === "/app.js") {
        return new Response("if (location.pathname.split('/')[1] === 'display') {}\nlocation.assign('/display/' + id);",
          { headers: { "content-type": "text/javascript", ...frame } });
      }
      if (url.pathname === "/api/offer") return Response.json({ sdp: "answer" });
      if (url.pathname === "/api/status") return Response.json({ name: "era" });
      return new Response("not found", { status: 404 });
    },
  });
  dir = mkdtempSync(join(tmpdir(), "ts-tailremote-"));
  const cli = join(dir, "tailremote");
  // A fake CLI: status, start/stop, direct token (read from a file so tests can rotate it).
  writeFileSync(join(dir, "status.txt"), STATUS(fake.port!!));
  writeFileSync(join(dir, "token.txt"), token);
  writeFileSync(cli, `#!/bin/sh
case "$1" in
  status) cat "${dir}/status.txt" ;;
  start|stop) echo "$1" >> "${dir}/actions.txt" ;;
  direct) [ "$2" = token ] && cat "${dir}/token.txt" ;;
esac
`);
  chmodSync(cli, 0o755);
  setTailRemoteBinary(cli);
});

afterAll(() => {
  fake.stop(true);
  setTailRemoteBinary(null);
});

const call = (path: string, init: RequestInit = {}) => {
  const request = new Request("http://toolsmith.local" + path, init);
  return handleRemoteDesktopApi(request, new URL(request.url));
};

describe("TailRemote status parsing", () => {
  test("parses the CLI status output", () => {
    const status = parseStatus(STATUS(7444));
    expect(status).toMatchObject({
      version: "2.5.1", minVersion: "2.5.1", supported: true, running: true, url: "https://era.example.ts.net:7443",
      direct: { enabled: true, port: 7444 }, sessions: "none", encoder: "sw_h264",
    });
    expect(status.displays).toEqual([
      { name: "Lenovo L24i", detail: "1920x1080, 60Hz", primary: true },
      { name: "Virtual", detail: "1280x720, 60Hz", primary: false },
    ]);
  });
});

describe("TailRemote minimum version", () => {
  test("compares dotted versions numerically", () => {
    expect(compareVersions("2.5.1", "2.5.1")).toBe(0);
    expect(compareVersions("2.5.0", "2.5.1")).toBe(-1);
    expect(compareVersions("2.10.0", "2.5.1")).toBe(1);
    expect(compareVersions("3", "2.5.1")).toBe(1);
    expect(isSupportedVersion("2.5.1")).toBe(true);
    expect(isSupportedVersion("2.6.0-beta")).toBe(true);
    expect(isSupportedVersion("2.4.9")).toBe(false);
    expect(isSupportedVersion("")).toBe(false);
  });

  test("an older TailRemote is reported and its viewer refused before any token is read", async () => {
    writeFileSync(join(dir, "status.txt"), STATUS(fake.port!, true, "2.4.0"));
    resetRemoteDesktopProxyCache();
    const before = seen.length;
    try {
      const status = await (await call("/api/remote-desktop"))!.json() as { remoteDesktop: { version: string; supported: boolean; minVersion: string } };
      expect(status.remoteDesktop).toMatchObject({ version: "2.4.0", supported: false, minVersion: "2.5.1" });
      const view = await call("/api/remote-desktop/view/");
      expect(view!.status).toBe(409);
      expect(await view!.text()).toContain("TailRemote 2.4.0 terlalu lama");
      expect(seen.length).toBe(before);
    } finally {
      writeFileSync(join(dir, "status.txt"), STATUS(fake.port!));
      resetRemoteDesktopProxyCache();
    }
  });
});

describe("viewer rewriting", () => {
  test("prefixes root-absolute links and injects the shim first in <head>", () => {
    const html = rewriteHtml('<html><head><link href="/style.css"><script src="/app.js"></script><a href="//cdn.x/y"></a></head></html>', BASE);
    expect(html).toContain(`href="${BASE}/style.css"`);
    expect(html).toContain(`src="${BASE}/app.js"`);
    expect(html).toContain('href="//cdn.x/y"');
    expect(html.indexOf("window.__tsBase")).toBeLessThan(html.indexOf("/app.js"));
  });

  test("injects the computer-cursor option after the shim and before the viewer", () => {
    const html = rewriteHtml('<html><head><script src="/app.js"></script></head></html>', BASE);
    const shim = html.indexOf("window.__tsBase"), cursor = html.indexOf("__tsmSetShowCursor");
    expect(cursor).toBeGreaterThan(shim);
    expect(cursor).toBeLessThan(html.indexOf("/app.js"));
  });

  test("the computer-cursor option forces showCursor on the offer and reports the session", async () => {
    const calls: { url: string; body?: string }[] = [];
    const win: Record<string, unknown> = {
      __tsmShowCursor: true,
      __tsUrl: (u: string) => BASE + u,
      fetch: async (i: string, o?: { body?: string }) => {
        calls.push({ url: i, body: o?.body });
        return new Response(JSON.stringify({ sessionID: "s1", sdp: "x" }), { status: 200 });
      },
    };
    const js = cursorScript().replace(/^<script>|<\/script>$/g, "");
    new Function("window", "localStorage", "location", js)(win, { getItem: () => null, setItem: () => {} }, { href: "http://h" + BASE + "/" });
    const fetch = win.fetch as (i: string, o?: object) => Promise<Response>;
    await fetch("/api/offer", { method: "POST", body: JSON.stringify({ sdp: "o", showCursor: false }) });
    expect(JSON.parse(calls[0]!.body!).showCursor).toBe(true);
    await new Promise((r) => setTimeout(r, 0));
    await (win.__tsmSetShowCursor as (v: boolean) => Promise<boolean>)(false);
    expect(calls[1]!.url).toBe(BASE + "/api/sessions/s1/stream");
    expect(JSON.parse(calls[1]!.body!)).toEqual({ showCursor: false });
  });

  test("rewrites location.pathname and location.assign in scripts", () => {
    const js = rewriteScript("a(location.pathname); location.assign('/display/' + id);");
    expect(js).toBe("a(window.__tsPath()); location.assign(window.__tsBase+'/display/' + id);");
  });

  test("only accepts a console base that ends with the view path", () => {
    const req = (base: string) => new Request("http://x/", { headers: { "x-toolsmith-base": base } });
    expect(viewBase(req(BASE))).toBe(BASE);
    expect(viewBase(req("/evil"))).toBe("/api/remote-desktop/view");
    expect(viewBase(req("/a/../api/remote-desktop/view"))).toBe("/api/remote-desktop/view");
    expect(viewBase(req('/x"><script>/api/remote-desktop/view'))).toBe("/api/remote-desktop/view");
  });
});

describe("remote desktop API", () => {
  test("status has no token", async () => {
    const res = (await call("/api/remote-desktop"))!;
    const body = await res.text();
    expect(res.status).toBe(200);
    expect(JSON.parse(body).remoteDesktop.direct.port).toBe(fake.port);
    expect(body).not.toContain(token);
  });

  test("proxies the viewer: token only server-side, frame headers same-origin, cookies dropped", async () => {
    resetRemoteDesktopProxyCache();
    const res = (await call("/api/remote-desktop/view/", { headers: { "x-toolsmith-base": BASE } }))!;
    const html = await res.text();
    expect(res.status).toBe(200);
    expect(res.headers.get("x-frame-options")).toBe("SAMEORIGIN");
    expect(res.headers.get("content-security-policy")).toBe("frame-ancestors 'self'");
    expect(res.headers.get("set-cookie")).toBeNull();
    expect(html).toContain(`src="${BASE}/app.js"`);
    expect(html).not.toContain(token);
    expect(html).not.toContain("sess-" + token);
    expect(seen.at(-1)!.cookie).toBe("tr_sess=sess-" + token);
    // The pairing code was exchanged exactly once; the session is cached.
    expect(seen.filter((r) => r.path.startsWith("/T/")).length).toBe(1);

    const js = await (await call("/api/remote-desktop/view/app.js", { headers: { "x-toolsmith-base": BASE } }))!.text();
    expect(js).toContain("window.__tsPath()");
    expect(seen.filter((r) => r.path.startsWith("/T/")).length).toBe(1);
  });

  test("POST gets TailRemote's own Origin", async () => {
    const res = (await call("/api/remote-desktop/view/api/offer", {
      method: "POST", headers: { "content-type": "application/json", origin: "https://console.example" }, body: "{}",
    }))!;
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({ sdp: "answer" });
    expect(seen.at(-1)!.origin).toBe(`http://127.0.0.1:${fake.port}`);
  });

  test("re-exchanges a rotated pairing code once on 401", async () => {
    token = "KODE02";
    writeFileSync(join(dir, "token.txt"), token);
    const exchangesBefore = seen.filter((r) => r.path.startsWith("/T/")).length;
    const res = (await call("/api/remote-desktop/view/api/status"))!;
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({ name: "era" });
    expect(seen.at(-1)!.cookie).toBe("tr_sess=sess-KODE02");
    expect(seen.filter((r) => r.path.startsWith("/T/")).length).toBe(exchangesBefore + 1);
  });

  test("falls back to the legacy tr_auth cookie when no session is issued", async () => {
    legacy = true;
    token = "token-panjang-legacy";
    writeFileSync(join(dir, "token.txt"), token);
    setTailRemoteBinary(join(dir, "tailremote")); // clears cached auth
    resetRemoteDesktopProxyCache();
    try {
      const res = (await call("/api/remote-desktop/view/api/status"))!;
      expect(res.status).toBe(200);
      expect(seen.at(-1)!.cookie).toBe("tr_auth=" + token);
    } finally {
      legacy = false;
      token = "KODE02";
      writeFileSync(join(dir, "token.txt"), token);
      setTailRemoteBinary(join(dir, "tailremote"));
      resetRemoteDesktopProxyCache();
    }
  });

  test("rejects path traversal and reports a stopped host", async () => {
    // URL parsing already normalizes "..": it never reaches the proxy.
    expect(await call("/api/remote-desktop/view/../../etc/passwd")).toBeNull();
    expect((await call("/api/remote-desktop/view/a/%2e%2e%5c%2e%2e/b"))!.status).toBe(400);
    writeFileSync(join(dir, "status.txt"), STATUS(fake.port!!, false));
    resetRemoteDesktopProxyCache();
    const res = (await call("/api/remote-desktop/view/"))!;
    expect(res.status).toBe(409);
    expect((await res.json()).error).toContain("tidak berjalan");
    writeFileSync(join(dir, "status.txt"), STATUS(fake.port!!));
  });

  test("start and stop run the CLI", async () => {
    expect((await call("/api/remote-desktop/start", { method: "POST" }))!.status).toBe(200);
    expect((await call("/api/remote-desktop/stop", { method: "POST" }))!.status).toBe(200);
    expect(await Bun.file(join(dir, "actions.txt")).text()).toBe("start\nstop\n");
    expect((await call("/api/remote-desktop/start"))!.status).toBe(405);
  });
});

describe("viewer sessions for the mobile app", () => {
  const ask = (path: string, headers: Record<string, string> = {}) => {
    const request = new Request("http://toolsmith.local" + path, { headers });
    return { request, url: new URL(request.url) };
  };
  const ticketFor = async () => {
    const res = await call("/api/remote-desktop/view-ticket", { method: "POST" });
    expect(res!.status).toBe(200);
    return await res!.json() as { ticket: string; path: string; expiresInSeconds: number };
  };

  test("a ticket is exchanged once for a viewer-only cookie", async () => {
    clearViewSessions();
    const { ticket, path, expiresInSeconds } = await ticketFor();
    expect(path).toBe("/api/remote-desktop/view/?ticket=" + ticket);
    expect(expiresInSeconds).toBe(60);

    const first = ask(path);
    const exchanged = authorizeViewRequest(first.request, first.url) as Response;
    expect(exchanged.status).toBe(303);
    expect(exchanged.headers.get("location")).toBe("/api/remote-desktop/view/");
    const cookie = exchanged.headers.get("set-cookie")!;
    expect(cookie).toContain(VIEW_COOKIE + "=");
    expect(cookie).toContain("Path=/api/remote-desktop/view");
    expect(cookie).toContain("HttpOnly");
    expect(cookie).not.toContain("Secure"); // plain http here; https and x-forwarded-proto add it

    const again = ask(path);
    expect((authorizeViewRequest(again.request, again.url) as Response).status).toBe(403);

    const session = cookie.split(";")[0]!;
    const viewer = ask("/api/remote-desktop/view/app.js", { cookie: "other=1; " + session });
    expect(authorizeViewRequest(viewer.request, viewer.url)).toBe("session");
  });

  test("the cookie opens nothing outside the viewer, and nothing without a valid session", () => {
    const status = ask("/api/remote-desktop", { cookie: VIEW_COOKIE + "=whatever-value-that-is-long" });
    expect(authorizeViewRequest(status.request, status.url)).toBeNull();
    const forged = ask("/api/remote-desktop/view/", { cookie: VIEW_COOKIE + "=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" });
    expect(authorizeViewRequest(forged.request, forged.url)).toBeNull();
    const plain = ask("/api/remote-desktop/view/");
    expect(authorizeViewRequest(plain.request, plain.url)).toBeNull();
    const junk = ask("/api/remote-desktop/view/?ticket=../../etc");
    expect((authorizeViewRequest(junk.request, junk.url) as Response).status).toBe(403);
  });

  test("Secure is set behind HTTPS", async () => {
    const { path } = await ticketFor();
    const secure = ask(path, { "x-forwarded-proto": "https" });
    expect((authorizeViewRequest(secure.request, secure.url) as Response).headers.get("set-cookie")).toContain("Secure");
  });

  test("view-ticket only answers POST", async () => {
    expect((await call("/api/remote-desktop/view-ticket"))!.status).toBe(405);
  });
});
