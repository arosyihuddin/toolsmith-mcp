import { z } from "zod";
import { sqlite } from "../../control-plane/db";
import { allowed, append, check, eventSchema, linkFor, now, shareable, type Change, type Link } from "./journal";
import { inventory, selection, status } from "./local";
import { archiveStream, audit, createLink, journalPage, page, secret, token } from "./hub";
import { ProjectError } from "./shared";
import { emitBrainChange, onBrainChange } from "./events";
import { emitDashboardEvent } from "../dashboard/events";

export const pairing = z.object({ endpoint: z.url(), brain: z.uuid(), invitation: secret, categories: selection });
type Pairing = z.infer<typeof pairing>;

/**
 * Plain HTTP is accepted only where the network already protects the traffic or
 * never leaves the machine: loopback, Tailscale (WireGuard-encrypted) and
 * private LAN or ULA ranges. Anything else must use HTTPS.
 */
export function privateHost(hostname: string): boolean {
  const host = hostname.toLowerCase().replace(/^\[|\]$/g, "");
  if (host === "localhost" || host === "::1") return true;
  if (/^f[cd][0-9a-f]{2}:/.test(host)) return true; // IPv6 unique local, Tailscale's fd7a:115c:a1e0::/48 included
  const parts = host.split(".");
  if (parts.length !== 4 || !parts.every((part) => /^\d{1,3}$/.test(part) && Number(part) <= 255)) return false;
  const [a, b] = parts.map(Number) as [number, number];
  return (
    a === 127 ||
    a === 10 ||
    (a === 100 && b >= 64 && b <= 127) || // Tailscale CGNAT 100.64.0.0/10
    (a === 172 && b >= 16 && b <= 31) ||
    (a === 192 && b === 168)
  );
}

async function post(endpoint: string, action: string, key: string, body: object) {
  const url = new URL(endpoint);
  check(
    (url.protocol === "https:" || (url.protocol === "http:" && privateHost(url.hostname))) &&
      !url.username &&
      !url.password &&
      !url.search &&
      !url.hash &&
      url.pathname === "/",
    "URL hub tidak valid",
    400,
  );
  try {
    const result = await fetch(new URL("/brain/v1/" + action, url), {
      method: "POST",
      redirect: "error",
      signal: AbortSignal.timeout(10000),
      headers: { "content-type": "application/json", authorization: "Bearer " + key },
      body: JSON.stringify({ protocol: 1, ...body }),
    });
    if (!result.ok) throw new ProjectError("Hub menolak permintaan", result.status);
    return await result.json();
  } catch (error) {
    if (error instanceof ProjectError) throw error;
    throw new ProjectError("Hub tidak terjangkau", 503);
  }
}

export async function preview(project: string, input: Pairing) {
  const hub = z
    .object({
      brain: z.uuid(),
      protocol: z.literal(1),
      replica: z.uuid(),
      categories: selection,
      summary: z.string().optional(),
      counts: z.record(z.string(), z.number()),
    })
    .parse(await post(input.endpoint, "preview", input.invitation, { brain: input.brain }));
  check(
    hub.brain === input.brain && JSON.stringify(hub.categories) === JSON.stringify(input.categories),
    "Periksa pilihan kategori",
  );
  return { hub, local: inventory(project, input.categories) };
}

const busy = new Set<string>();
export async function join(project: string, input: Pairing) {
  check(!busy.has(project) && !linkFor(project), "Proyek sedang digunakan");
  busy.add(project);
  try {
    const overview = await preview(project, input);
    check(!overview.local.blocked.length, "Tinjau data yang ditahan sebelum memasangkan proyek", 422);
    check(
      !sqlite.query("SELECT 1 FROM brain_links WHERE brain=?").get(input.brain),
      "Brain sudah aktif di runtime ini",
    );
    const credential = token();
    const replica = crypto.randomUUID();
    const result = await post(input.endpoint, "join", input.invitation, {
      brain: input.brain,
      replica,
      credential,
      categories: input.categories,
    });
    z.object({ protocol: z.literal(1), brain: z.literal(input.brain) }).parse(result);
    try {
      createLink(project, input.brain, replica, input.categories, input.endpoint, credential);
    } catch (error) {
      await post(input.endpoint, "leave", credential, { brain: input.brain, replica }).catch(() => {});
      throw error;
    }
  } finally {
    busy.delete(project);
  }
  return sync(project);
}

function apply(link: Link, sent: ReturnType<typeof journalPage>, result: z.infer<typeof page>) {
  const { project, brain } = link;
  const live = linkFor(project);
  check(live?.replica === link.replica && live.state !== "disconnecting", "Replika berubah");
  check(result.brain === brain, "Tujuan berbeda");
  let { cursor, checkpoint } = link;
  for (const { seq, event } of result.entries) {
    check(seq > cursor && allowed(link, event.kind) && shareable(event), "Respons hub tidak valid", 422);
    append(project, brain, event, false, true);
    cursor = seq;
    checkpoint = event.revision;
  }
  for (const { event } of sent.entries) {
    sqlite.run("UPDATE brain_events SET pending=0 WHERE project=? AND brain=? AND revision=?", [
      project,
      brain,
      event.revision,
    ]);
  }
  sqlite.run("UPDATE brain_links SET cursor=?,checkpoint=?,synced=?,state=? WHERE project=?", [
    cursor,
    checkpoint,
    now(),
    result.more || sent.more ? "pending" : "ready",
    project,
  ]);
}

/** Syncs in progress, so a second caller (the console's retry) waits for the result instead of reading a stale state. */
const inProgress = new Map<string, Promise<unknown>>();

export async function sync(project: string): Promise<ReturnType<typeof status>> {
  const running = inProgress.get(project);
  if (running) { await running.catch(() => {}); return status(project); }
  if (busy.has(project)) return status(project);
  const run = syncOnce(project);
  inProgress.set(project, run);
  try { return await run; } finally { inProgress.delete(project); }
}

async function syncOnce(project: string) {
  const link = linkFor(project);
  check(link?.mode === "replica" && link.endpoint && link.credential, "Replika tidak aktif");
  const stateBefore = link.state;
  busy.add(project);
  try {
    const identity = { brain: link.brain, replica: link.replica };
    if (link.state === "disconnecting") {
      try {
        await post(link.endpoint, "leave", link.credential, identity);
      } catch (error) {
        if (!(error instanceof ProjectError && error.status === 403)) throw error;
      }
      sqlite.run("DELETE FROM brain_links WHERE project=? AND replica=?", [project, link.replica]);
      return status(project);
    }
    const sent = journalPage(link, 0, true);
    const response = await post(link.endpoint, "exchange", link.credential, {
      ...identity,
      cursor: link.cursor,
      checkpoint: link.checkpoint,
      changes: sent.entries.map((row) => row.event),
    });
    const result = page.parse(response);
    sqlite.transaction(() => apply(link, sent, result))();
    if (result.entries.length) emitBrainChange({ project, brain: link.brain, source: "remote" });
  } catch (error) {
    const code = error instanceof ProjectError ? error.status : 0;
    const state =
      code === 403
        ? "revoked"
        : code === 426
          ? "incompatible"
          : code === 412
            ? "restore_required"
            : code === 503
              ? "offline"
              : "rejected";
    if (link.state !== "disconnecting")
      sqlite.run("UPDATE brain_links SET state=? WHERE project=? AND replica=? AND state!='disconnecting'", [
        state,
        project,
        link.replica,
      ]);
  } finally {
    busy.delete(project);
    // Online, offline, revoked: the console shows the state, so tell it when it changes.
    if (linkFor(project)?.state !== stateBefore) emitDashboardEvent({ type: "brain.updated", data: { project, source: "state" } });
    followUp(project);
  }
  return status(project);
}

// Read the restored hub before changing the local cursor. A failed page must
// leave the replica and all queued operations available for another attempt.
async function restoredJournal(link: Link) {
  check(link.endpoint && link.credential, "Replika tidak aktif");
  const events = new Map<string, Change>();
  let cursor = 0;
  let checkpoint: string | null = null;
  for (;;) {
    const response = await post(link.endpoint, "exchange", link.credential, {
      brain: link.brain,
      replica: link.replica,
      cursor,
      checkpoint,
      changes: [],
    });
    const result = page.parse(response);
    check(result.brain === link.brain && (!result.more || result.entries.length), "Halaman hub tidak valid");
    for (const { seq, event } of result.entries) {
      check(seq > cursor && allowed(link, event.kind) && shareable(event), "Revisi hub tidak valid", 422);
      events.set(event.revision, event);
      cursor = seq;
      checkpoint = event.revision;
    }
    if (!result.more) return { events, cursor, checkpoint };
  }
}

export async function recover(link: Link) {
  const { project, brain, replica } = link;
  check(!busy.has(project) && link.state === "restore_required", "Pemulihan tidak tersedia");
  busy.add(project);
  try {
    const remote = await restoredJournal(link);
    sqlite.transaction(() => {
      check(linkFor(project)?.replica === replica, "Replika berubah");
      check(!status(project).conflicts, "Selesaikan konflik lokal dahulu");
      const archive = archiveStream(project, brain);
      const local = sqlite
        .query<{ payload: string }, string[]>(
          "SELECT payload FROM brain_events WHERE project=? AND brain=? ORDER BY seq",
        )
        .all(project, archive);
      for (const event of remote.events.values()) append(project, brain, event, false, true);

      // Replay operations, including deletes, in causal order. An event lost
      // from another origin needs a new ID and this replica's own authority.
      const replacements = new Map<string, string>();
      for (const row of local) {
        const event = eventSchema.parse(JSON.parse(row.payload));
        if (remote.events.has(event.revision)) {
          check(JSON.stringify(remote.events.get(event.revision)) === JSON.stringify(event), "Revisi berbeda");
          continue;
        }
        check(allowed(link, event.kind) && shareable(event), "Tinjau data sebelum pemulihan", 422);
        event.parents = event.parents.map((parent) => replacements.get(parent) ?? parent);
        if (event.origin !== replica) {
          const revision = crypto.randomUUID();
          replacements.set(event.revision, revision);
          event.revision = revision;
          event.origin = replica;
        }
        append(project, brain, event, true, true);
      }
      sqlite.run("UPDATE brain_links SET cursor=?,checkpoint=?,state='pending' WHERE project=?", [
        remote.cursor,
        remote.checkpoint,
        project,
      ]);
      audit(project, "brain_restore", replica);
    })();
  } finally {
    busy.delete(project);
  }
  return sync(project);
}

export async function disconnect(link: Link, keepPending: boolean) {
  const { project } = link;
  check(!busy.has(project), "Tunggu sinkronisasi selesai");
  const info = status(project);
  check(!info.conflicts, "Selesaikan konflik sebelum memutuskan tautan");
  check(!info.pending || keepPending, "Konfirmasi simpan perubahan tertunda secara lokal");
  audit(project, "brain_disconnect", link.replica);
  if (link.mode === "hub") {
    sqlite.run("DELETE FROM brain_links WHERE project=?", [project]);
    return status(project);
  }
  sqlite.run("UPDATE brain_links SET state='disconnecting' WHERE project=?", [project]);
  return sync(project);
}

/* ------------------------------ event-driven sync ------------------------------ */

/**
 * Replicas sync when something changed, never on a timer:
 * - a local write to a shared brain schedules a sync shortly after (several
 *   writes in a row share one);
 * - each replica keeps one watch stream open to its hub, and the hub announces
 *   new journal entries on it;
 * - a sync that leaves work behind (more pages, offline hub, pending leave)
 *   schedules its own follow-up, backing off while the hub is unreachable.
 * Only a hub too old for watch streams is asked on a slow schedule.
 */
const LOCAL_DEBOUNCE_MS = 300;
const LEGACY_INTERVAL_MS = 30_000;
const timers = new Map<string, ReturnType<typeof setTimeout>>();
const backoff = new Map<string, number>();
const streams = new Map<string, { replica: string; controller: AbortController }>();
let running = false;

function replicaLinks() {
  return sqlite.query<Link, []>("SELECT * FROM brain_links WHERE mode='replica'").all();
}

function schedule(project: string, delay: number) {
  if (!running) return;
  const existing = timers.get(project);
  if (existing) clearTimeout(existing);
  const timer = setTimeout(() => { timers.delete(project); void runSync(project); }, delay);
  timer.unref?.();
  timers.set(project, timer);
}

async function runSync(project: string) {
  if (busy.has(project)) { schedule(project, 500); return; }
  await sync(project).catch(() => {});
}

/**
 * Whatever started a sync (an event, the console's retry, join or disconnect),
 * what is left decides the next one: more pages right away, an unreachable hub
 * or a pending leave with backoff, nothing once it is in step.
 */
function followUp(project: string) {
  if (!running) return;
  const state = linkFor(project)?.state;
  if (state === "pending") { backoff.delete(project); schedule(project, 0); }
  else if (state === "offline" || state === "disconnecting") {
    const delay = Math.min((backoff.get(project) ?? 500) * 2, 60_000);
    backoff.set(project, delay);
    schedule(project, delay);
  } else backoff.delete(project);
  queueMicrotask(reconcile);
}

/** Open a watch stream to the hub; returns false when the hub has no watch support. */
async function watch(link: Link, signal: AbortSignal): Promise<"closed" | "unsupported" | "denied"> {
  check(link.endpoint && link.credential, "Replika tidak aktif");
  const response = await fetch(new URL("/brain/v1/watch", link.endpoint), {
    method: "POST",
    redirect: "error",
    signal,
    headers: { "content-type": "application/json", authorization: "Bearer " + link.credential, accept: "text/event-stream" },
    body: JSON.stringify({ protocol: 1, brain: link.brain, replica: link.replica }),
  });
  if (response.status === 404 || response.status === 405 || response.status === 400) return "unsupported";
  if (response.status === 403) return "denied";
  if (!response.ok || !response.body) throw new Error("watch " + response.status);
  // Connected: catch up once on anything missed while the stream was down.
  backoff.delete("watch:" + link.replica);
  schedule(link.project, 0);
  const decoder = new TextDecoder();
  let buffer = "";
  for await (const chunk of response.body as unknown as AsyncIterable<Uint8Array>) {
    buffer += decoder.decode(chunk, { stream: true });
    let index: number;
    while ((index = buffer.indexOf("\n\n")) >= 0) {
      const message = buffer.slice(0, index);
      buffer = buffer.slice(index + 2);
      const data = message.split("\n").find((line) => line.startsWith("data:"))?.slice(5).trim();
      if (!data) continue;
      try {
        const { seq } = JSON.parse(data) as { seq?: number };
        const current = linkFor(link.project);
        if (typeof seq === "number" && current?.replica === link.replica && seq > current.cursor) schedule(link.project, 0);
      } catch {}
    }
    if (buffer.length > 64_000) buffer = "";
  }
  return "closed";
}

function startWatch(link: Link) {
  const controller = new AbortController();
  streams.set(link.project, { replica: link.replica, controller });
  const key = "watch:" + link.replica;
  void (async () => {
    while (running && !controller.signal.aborted) {
      let result: "closed" | "unsupported" | "denied" | "error" = "error";
      const opened = Date.now();
      try { result = await watch(link, controller.signal); } catch { result = "error"; }
      if (controller.signal.aborted || !running) break;
      if (result === "denied") {
        // A revoked replica fails its exchange too, and sync records that. A hub
        // from before watch streams also answers 403 to the unknown route while
        // its exchange still works: that one is asked on a slow schedule instead.
        await sync(link.project).catch(() => {});
        const state = linkFor(link.project)?.state;
        if (state !== "ready" && state !== "pending") break;
        result = "unsupported";
      }
      if (result === "unsupported") { schedule(link.project, LEGACY_INTERVAL_MS); await sleep(LEGACY_INTERVAL_MS, controller.signal); continue; }
      // A stream that stayed up a while was healthy: reconnect quickly. Otherwise back off.
      const delay = Date.now() - opened > 30_000 ? 1_000 : Math.min((backoff.get(key) ?? 500) * 2, 60_000);
      backoff.set(key, delay);
      await sleep(delay, controller.signal);
    }
  })();
}

function sleep(ms: number, signal: AbortSignal) {
  return new Promise<void>((resolve) => {
    const timer = setTimeout(resolve, ms);
    signal.addEventListener("abort", () => { clearTimeout(timer); resolve(); }, { once: true });
  });
}

/** Keep one watch stream per active replica link, and none for links that are gone. */
function reconcile() {
  if (!running) return;
  const links = new Map(replicaLinks().map((link) => [link.project, link]));
  for (const [project, stream] of streams) {
    const link = links.get(project);
    if (!link || link.replica !== stream.replica || !["ready", "offline", "pending"].includes(link.state)) {
      stream.controller.abort();
      streams.delete(project);
    }
  }
  for (const link of links.values()) {
    if (["ready", "offline", "pending"].includes(link.state) && !streams.has(link.project)) startWatch(link);
  }
}

export function startSync() {
  running = true;
  const unsubscribe = onBrainChange((change) => {
    if (change.source !== "local") return;
    const link = linkFor(change.project);
    if (link?.mode === "replica" && link.brain === change.brain) schedule(change.project, LOCAL_DEBOUNCE_MS);
  });
  // Startup: bring every replica up to date once, then wait for events.
  for (const link of replicaLinks()) if (["ready", "offline", "pending", "disconnecting"].includes(link.state)) schedule(link.project, 0);
  reconcile();
  return () => {
    running = false;
    unsubscribe();
    for (const timer of timers.values()) clearTimeout(timer);
    timers.clear();
    for (const stream of streams.values()) stream.controller.abort();
    streams.clear();
  };
}
