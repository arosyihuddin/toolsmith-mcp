import { createHash, randomBytes } from "node:crypto";
import { z } from "zod";
import { sqlite } from "../../control-plane/db";
import { allowed, append, check, eventSchema, linkFor, now, shareable, type Link, type Kind } from "./journal";
import { inventory, selection } from "./local";
import { ProjectError } from "./shared";

export const digest = (value: string) => createHash("sha256").update(value).digest("hex");
export const token = () => randomBytes(32).toString("base64url");
export const secret = z.string().regex(/^[A-Za-z0-9_-]{43}$/);
export const pageSize = 8;

export function audit(project: string, action: string, detail = "") {
  sqlite.run("INSERT INTO project_activity(id,project_id,agent,action,detail,created_at) VALUES(?,?,'Brain',?,?,?)", [
    crypto.randomUUID(),
    project,
    action,
    detail,
    now(),
  ]);
}

export function archiveStream(project: string, brain: string) {
  const archive = crypto.randomUUID();
  const result = sqlite.run("UPDATE brain_events SET brain=?,pending=0 WHERE project=? AND brain=?", [
    archive,
    project,
    brain,
  ]);
  if (result.changes) audit(project, "brain_archive", archive);
  return archive;
}

export function createLink(
  project: string,
  brain: string,
  replica: string,
  kinds: Kind[],
  endpoint?: string,
  credential?: string,
) {
  return sqlite.transaction(() => {
    check(!linkFor(project), "Proyek sudah terhubung");
    check(!sqlite.query("SELECT 1 FROM brain_links WHERE brain=?").get(brain), "Brain sudah aktif di runtime ini");
    // A new pairing gets a fresh stream. Old revisions stay available for recovery.
    archiveStream(project, brain);
    sqlite.run(
      "INSERT INTO brain_links(project,brain,replica,mode,categories,endpoint,credential,state) VALUES(?,?,?,?,?,?,?,?)",
      [
        project,
        brain,
        replica,
        endpoint ? "replica" : "hub",
        JSON.stringify(kinds),
        endpoint ?? null,
        credential ?? null,
        endpoint ? "pending" : "ready",
      ],
    );
    const snapshot = inventory(project, kinds, true);
    check(!snapshot.blocked.length, "Tinjau data yang ditahan sebelum memasangkan proyek", 422);
    audit(project, "brain_link", brain);
    return snapshot;
  })();
}

export function invite(link: Link) {
  check(link.mode === "hub", "Khusus hub");
  const invitation = token();
  const expires = Date.now() + 600000;
  sqlite.run("DELETE FROM brain_peers WHERE expires<=?", [Date.now()]);
  sqlite.run("INSERT INTO brain_peers(digest,project,expires) VALUES(?,?,?)", [
    digest(invitation),
    link.project,
    expires,
  ]);
  audit(link.project, "brain_invite");
  return { brain: link.brain, invitation, expires };
}

const exchange = z.object({
  protocol: z.literal(1),
  brain: z.uuid(),
  replica: z.uuid(),
  cursor: z.int().nonnegative(),
  checkpoint: z.uuid().nullable(),
  changes: z.array(eventSchema).max(pageSize),
});
export const page = z.object({
  protocol: z.literal(1),
  brain: z.uuid(),
  entries: z.array(z.object({ seq: z.int().positive(), event: eventSchema })).max(pageSize),
  more: z.boolean(),
});
export function journalPage(link: Link, cursor: number, pending: boolean) {
  const rows = sqlite
    .query<{ seq: number; payload: string }, (string | number)[]>(
      `
    SELECT seq,payload FROM brain_events WHERE project=? AND brain=? AND pending=? AND seq>? ORDER BY seq LIMIT ?`,
    )
    .all(link.project, link.brain, Number(pending), cursor, pageSize + 1);
  return {
    protocol: 1,
    brain: link.brain,
    more: rows.length > pageSize,
    entries: rows
      .slice(0, pageSize)
      .map((row) => ({ seq: row.seq, event: eventSchema.parse(JSON.parse(row.payload)) })),
  };
}

type Peer = { project: string; replica: string | null; expires: number | null };
function processRequest(action: string, key: string, input: unknown) {
  const hash = digest(key);
  const peer = sqlite.query<Peer, string[]>("SELECT * FROM brain_peers WHERE digest=? AND revoked=0").get(hash);
  check(peer && (!peer.expires || peer.expires > Date.now()), "Akses ditolak", 403);
  const link = linkFor(peer.project);
  check(link?.mode === "hub", "Akses ditolak", 403);
  const { project, brain } = link;
  const target = z.object({ brain: z.uuid(), protocol: z.number() }).parse(input);
  check(target.brain === brain, "Akses ditolak", 403);
  check(target.protocol === 1, "Versi protokol berbeda", 426);
  const kinds = selection.parse(JSON.parse(link.categories));
  if (!peer.replica) {
    if (action === "preview")
      return { protocol: 1, brain, replica: link.replica, categories: kinds, ...inventory(project, kinds) };
    check(action === "join", "Undangan tidak berlaku", 403);
    const join = z.object({ replica: z.uuid(), credential: secret, categories: selection }).parse(input);
    check(JSON.stringify(join.categories) === link.categories, "Kategori berbeda");
    check(join.credential !== key, "Gunakan kredensial replika tersendiri", 400);
    check(
      join.replica !== link.replica && !sqlite.query("SELECT 1 FROM brain_peers WHERE replica=?").get(join.replica),
      "Replika sudah terdaftar",
    );
    sqlite.run("UPDATE brain_peers SET digest=?,replica=?,expires=NULL WHERE digest=?", [
      digest(join.credential),
      join.replica,
      hash,
    ]);
    audit(project, "brain_join", join.replica);
    return { protocol: 1, brain };
  }
  const { replica } = z.object({ replica: z.uuid() }).parse(input);
  check(replica === peer.replica, "Akses ditolak", 403);
  if (action === "leave") {
    sqlite.run("UPDATE brain_peers SET revoked=1 WHERE digest=?", [hash]);
    audit(project, "brain_leave", replica);
    return { ok: true };
  }
  check(action === "exchange", "Akses ditolak", 403);
  const request = exchange.parse(input);
  if (request.cursor)
    check(
      sqlite
        .query("SELECT 1 FROM brain_events WHERE project=? AND brain=? AND seq=? AND revision=?")
        .get(project, brain, request.cursor, request.checkpoint),
      "Posisi baca berubah",
      412,
    );
  for (const event of request.changes) {
    check(event.origin === replica && allowed(link, event.kind) && shareable(event), "Perubahan ditolak", 422);
    append(project, brain, event, false, true);
  }
  if (request.changes.length) audit(project, "brain_receive", replica);
  return journalPage(link, request.cursor, false);
}

// Dedicated credentials are valid only on this exact route family, never on the dashboard or MCP.
export async function handleReplication(request: Request, action: string) {
  const json = (value: unknown, status = 200) =>
    Response.json(value, { status, headers: { "cache-control": "no-store" } });
  try {
    check(request.method === "POST", "Metode ditolak", 405);
    const key = request.headers.get("authorization")?.match(/^Bearer ([\w-]{43})$/)?.[1];
    check(key, "Akses ditolak", 403);
    check(Number(request.headers.get("content-length") ?? Infinity) <= 12000000, "Ukuran permintaan ditolak", 413);
    const input = await request.json();
    return json(sqlite.transaction(() => processRequest(action, key, input))());
  } catch (error) {
    const status = error instanceof ProjectError ? error.status : 400;
    console.warn("Brain replication rejected", status);
    return json({ error: "Permintaan sinkronisasi ditolak" }, status);
  }
}
