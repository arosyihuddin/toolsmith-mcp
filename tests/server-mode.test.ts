import { describe, expect, test } from "bun:test";
import { extractSites, parseNginxConfig } from "../src/modules/server/nginx";
import { parsePm2List, pm2ToService } from "../src/modules/server/pm2";
import { parseSs, splitAddress } from "../src/modules/server/ports";
import { DockerLogDecoder } from "../src/modules/server/docker";
import { parseShow } from "../src/modules/server/systemd";
import { journalLine } from "../src/modules/server/systemd";
import { lineTime, summarizeAccess } from "../src/modules/server/logs";
import { detectLevel, stripAnsi } from "../src/modules/server/util";

describe("nginx config", () => {
  const conf = `
    user www-data; # comment
    error_log /var/log/nginx/error.log;
    http {
      access_log /var/log/nginx/access.log;
      server {
        listen 80;
        server_name example.com www.example.com;
        return 301 https://$host$request_uri;
      }
      server {
        listen 443 ssl http2;
        listen [::]:443 ssl;
        server_name api.example.com;
        ssl_certificate /etc/letsencrypt/live/api.example.com/fullchain.pem;
        access_log /var/log/nginx/api.access.log combined;
        location / { proxy_pass http://127.0.0.1:3000; }
        location /ws { proxy_pass "http://127.0.0.1:3001"; proxy_set_header Upgrade $http_upgrade; }
      }
      server { listen 8080 default_server; server_name _; root /srv/www; }
    }`;
  test("finds sites, ports, upstreams, certificates and logs", () => {
    const { sites, accessLog, errorLog } = extractSites(parseNginxConfig(conf));
    expect(accessLog).toBe("/var/log/nginx/access.log");
    expect(errorLog).toBe("/var/log/nginx/error.log");
    expect(sites).toHaveLength(3);
    expect(sites[0]!.serverNames).toEqual(["example.com", "www.example.com"]);
    expect(sites[1]!.listen).toEqual([{ port: 443, ssl: true, address: undefined }, { port: 443, ssl: true, address: "::" }]);
    expect(sites[1]!.upstreams).toEqual([{ location: "/", target: "http://127.0.0.1:3000" }, { location: "/ws", target: "http://127.0.0.1:3001" }]);
    expect(sites[1]!.certificate).toBe("/etc/letsencrypt/live/api.example.com/fullchain.pem");
    expect(sites[1]!.accessLog).toBe("/var/log/nginx/api.access.log");
    expect(sites[2]!.serverNames).toEqual([]);
    expect(sites[2]!.root).toBe("/srv/www");
    expect(sites[2]!.listen[0]!.port).toBe(8080);
  });
  test("records line numbers", () => {
    const [first] = parseNginxConfig("\n\nworker_processes 2;\n");
    expect(first!.line).toBe(3);
  });
});

describe("pm2", () => {
  test("parses jlist with leading warnings", () => {
    const out = `>>>> In-memory PM2 is out-of-date\n[{"name":"api","pm_id":0,"pid":1234,"monit":{"cpu":1.5,"memory":52428800},"pm2_env":{"status":"online","pm_uptime":1798400000000,"restart_time":3,"namespace":"default","pm_out_log_path":"/home/u/.pm2/logs/api-out.log","env":{"PORT":"3000","SECRET":"x"}}},{"name":"worker","pm_id":1,"pid":0,"pm2_env":{"status":"errored","restart_time":15}}]`;
    const list = parsePm2List(out);
    expect(list).toHaveLength(2);
    const api = pm2ToService(list[0]!);
    expect(api).toMatchObject({ id: "pm2:0", name: "api", status: "running", restarts: 3, cpuPercent: 1.5, memoryBytes: 52428800, pid: 1234, ports: [{ port: 3000, protocol: "tcp" }], hasLogs: true });
    expect(api.group).toBeUndefined();
    expect(pm2ToService(list[1]!)).toMatchObject({ status: "failed", pid: undefined, hasLogs: false });
  });
  test("bad output gives an empty list", () => {
    expect(parsePm2List("not json")).toEqual([]);
  });
});

describe("ports", () => {
  test("splits IPv4, IPv6, wildcard and interface-scoped addresses", () => {
    expect(splitAddress("0.0.0.0:80")).toEqual({ address: "0.0.0.0", port: 80 });
    expect(splitAddress("[::]:22")).toEqual({ address: "::", port: 22 });
    expect(splitAddress("*:443")).toEqual({ address: "*", port: 443 });
    expect(splitAddress("127.0.0.53%lo:53")).toEqual({ address: "127.0.0.53", port: 53 });
    expect(splitAddress("[fd7a:115c::1]%tailscale0:7443")).toEqual({ address: "fd7a:115c::1", port: 7443 });
  });
  test("parses ss output with and without process info", () => {
    const ports = parseSs([
      'tcp   LISTEN 0 511 0.0.0.0:80 0.0.0.0:* users:(("nginx",pid=900,fd=6),("nginx",pid=901,fd=6))',
      "tcp   LISTEN 0 4096 127.0.0.1:5432 0.0.0.0:*",
      'udp   UNCONN 0 0 0.0.0.0:5353 0.0.0.0:* users:(("avahi",pid=50,fd=12))',
    ].join("\n"));
    expect(ports).toEqual([
      { protocol: "tcp", address: "0.0.0.0", port: 80, process: "nginx", pid: 900, exposure: "public" },
      { protocol: "tcp", address: "127.0.0.1", port: 5432, process: undefined, pid: undefined, exposure: "local" },
      { protocol: "udp", address: "0.0.0.0", port: 5353, process: "avahi", pid: 50, exposure: "public" },
    ]);
  });
});

describe("docker log stream", () => {
  const frame = (stream: number, text: string) => {
    const body = new TextEncoder().encode(text);
    const header = new Uint8Array(8);
    header[0] = stream;
    new DataView(header.buffer).setUint32(4, body.length);
    return new Uint8Array([...header, ...body]);
  };
  test("demultiplexes frames split across chunks", () => {
    const decoder = new DockerLogDecoder();
    const bytes = new Uint8Array([...frame(1, "2026-12-28T02:03:35.127Z hello\n"), ...frame(2, "2026-12-28T02:03:36.000Z \u001b[31mERR\u001b[0m boom\npart")]);
    const lines = [...decoder.push(bytes.subarray(0, 13)), ...decoder.push(bytes.subarray(13)), ...decoder.flush()];
    expect(lines.map((l) => [l.stream, l.text, l.level])).toEqual([["stdout", "hello", "info"], ["stderr", "ERR boom", "error"], ["stderr", "part", "info"]]);
    expect(lines[0]!.t).toBe("2026-12-28T02:03:35.127Z");
  });
  test("passes TTY output through", () => {
    const decoder = new DockerLogDecoder();
    expect(decoder.push(new TextEncoder().encode("plain line one\nplain line two\n")).map((l) => l.text)).toEqual(["plain line one", "plain line two"]);
  });
});

describe("systemd", () => {
  test("parses show blocks", () => {
    expect(parseShow("Id=a.service\nMainPID=10\n\nId=b.service\nMainPID=0\n")).toEqual([{ Id: "a.service", MainPID: "10" }, { Id: "b.service", MainPID: "0" }]);
  });
  test("journal lines keep the worse of priority and text", () => {
    expect(journalLine(JSON.stringify({ MESSAGE: "ERROR: disk full", PRIORITY: "6", __REALTIME_TIMESTAMP: "1798423411000000" }))).toEqual({ t: new Date(1798423411000).toISOString(), text: "ERROR: disk full", level: "error" });
    expect(journalLine(JSON.stringify({ MESSAGE: [104, 105], PRIORITY: "3" }))?.text).toBe("hi");
    expect(journalLine("{")).toBeNull();
  });
});

describe("log helpers", () => {
  test("finds timestamps in common formats", () => {
    expect(lineTime("2026-12-28T10:00:00.123Z info started")).toBe("2026-12-28T10:00:00.123Z");
    expect(lineTime('1.2.3.4 - - [28/Dec/2026:10:00:00 +0700] "GET / HTTP/1.1" 200 5')).toBe("2026-12-28T03:00:00.000Z");
    expect(lineTime("no time here")).toBeUndefined();
  });
  test("detects levels and strips colours", () => {
    expect(detectLevel("[WRN] slow query")).toBe("warn");
    expect(detectLevel("Traceback (most recent call last):")).toBe("error");
    expect(detectLevel("GET /error-page 200")).toBe("error"); // words still count outside access logs
    expect(detectLevel("server listening")).toBe("info");
    expect(stripAnsi("\u001b[1;32mok\u001b[0m")).toBe("ok");
  });
  test("summarises an nginx access log", () => {
    const lines = [
      '1.1.1.1 - - [28/Dec/2026:10:00:00 +0700] "GET /api/users?id=1 HTTP/1.1" 200 120 "-" "curl"',
      '1.1.1.1 - - [28/Dec/2026:10:00:01 +0700] "GET /api/users HTTP/1.1" 500 10 "-" "curl"',
      '2.2.2.2 - - [28/Dec/2026:10:00:02 +0700] "POST /login HTTP/1.1" 404 - "-" "x"',
      "garbage",
    ];
    const s = summarizeAccess(lines, "/var/log/nginx/access.log");
    expect(s.requests).toBe(3);
    expect(s.status).toEqual({ "2xx": 1, "3xx": 0, "4xx": 1, "5xx": 1, other: 0 });
    expect(s.topPaths[0]).toEqual({ path: "/api/users", count: 2 });
    expect(s.topErrorPaths).toContainEqual({ status: 500, path: "/api/users", count: 1 });
    expect(s.topIps[0]).toEqual({ ip: "1.1.1.1", count: 2 });
    expect(s.bytes).toBe(130);
    expect(s.from).toBe("2026-12-28T03:00:00.000Z");
  });
});

describe("systemd names", () => {
  test("unescapes \\xNN in unit names", async () => {
    const { unescapeUnit } = await import("../src/modules/server/systemd");
    expect(unescapeUnit("app-limine\\x2dsnapper\\x2dnotify@autostart")).toBe("app-limine-snapper-notify@autostart");
  });
});

describe("explicit levels win over words", () => {
  test.each([
    ['time="2026" level=info msg="restarting container" exitCode=1 failed', "info"],
    ['{"level":30,"msg":"request failed"}', "info"],
    ['{"level":"warn","msg":"slow"}', "warn"],
    ["2026/12/28 12:01:00 [error] 123#0: connect() failed", "error"],
    ["2026/12/28 12:59:01 [warn] live warning", "warn"],
    ["2026-12-28T02:03:35Z WRN removing partitions", "warn"],
    ["2026-12-28 10:00:00 INFO job failed=0", "info"],
    ["ERROR: database unreachable", "error"],
    ["upload failed after 3 retries", "error"],
  ])("%s", (text, level) => {
    expect(detectLevel(text)).toBe(level as ReturnType<typeof detectLevel>);
  });
});
