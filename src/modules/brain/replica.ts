import { z } from "zod";
import { sqlite } from "../../control-plane/db";
import { allowed, append, check, eventSchema, linkFor, now, shareable, type Change, type Link } from "./journal";
import { inventory, selection, status } from "./local";
import { archiveStream, audit, createLink, journalPage, page, secret, token } from "./hub";
import { ProjectError } from "./shared";

export const pairing = z.object({ endpoint: z.url(), brain: z.uuid(), invitation: secret, categories: selection });
type Pairing = z.infer<typeof pairing>;

async function post(endpoint: string, action: string, key: string, body: object) {
  const url = new URL(endpoint);
  const loopback = ["127.0.0.1", "[::1]"].includes(url.hostname);
  check(
    (url.protocol === "https:" || (loopback && url.protocol === "http:")) &&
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

export async function sync(project: string) {
  if (busy.has(project)) return status(project);
  const link = linkFor(project);
  check(link?.mode === "replica" && link.endpoint && link.credential, "Replika tidak aktif");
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

export function startSync() {
  const retry = new Map<string, { at: number; delay: number }>();
  const timer = setInterval(() => {
    const replicas = sqlite
      .query<Link, []>(
        `SELECT * FROM brain_links WHERE mode='replica'
      AND state IN ('ready','offline','pending','disconnecting')`,
      )
      .all();
    for (const link of replicas) {
      const previous = retry.get(link.replica);
      if (busy.has(link.project) || (previous && previous.at > Date.now())) continue;
      void sync(link.project)
        .then((info) => {
          const state = "state" in info ? info.state : "local";
          const delay =
            state === "offline" || state === "disconnecting"
              ? Math.min((previous?.delay ?? 1000) * 2, 60000)
              : state === "pending"
                ? 0
                : 5000;
          if (state === "local") retry.delete(link.replica);
          else retry.set(link.replica, { at: Date.now() + delay, delay });
        })
        .catch(() => console.warn("Brain sync unavailable"));
    }
  }, 1000);
  timer.unref();
  return () => clearInterval(timer);
}
