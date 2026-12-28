import { parseMemory as parsed } from "./memory-format";
import { emitBrainChange } from "./events";
import { z } from "zod";
import { sqlite } from "../../control-plane/db";
import type { brainLinks } from "../../control-plane/db/schema";
import { ProjectError, redactSecrets } from "./shared";

export type Link = typeof brainLinks.$inferSelect;
export const categories = z.enum(["summary", "handoff", "todo", "decision", "knowledge"]);
export type Kind = z.infer<typeof categories>;
const strings = z.array(z.string().max(500));
export const content = z.discriminatedUnion("kind", [
  z.strictObject({ kind: z.literal("summary"), text: z.string().max(40000) }),
  z.strictObject({
    kind: z.literal("todo"),
    title: z.string().min(1).max(500),
    status: z.enum(["pending", "in_progress", "completed"]),
    position: z.int(),
  }),
  z.strictObject({
    kind: z.literal("handoff"),
    summary: z.string().min(1).max(8000),
    done: strings.max(50),
    next: strings.max(50),
    files: strings.max(200),
    pinned: z.boolean(),
  }),
  z.strictObject({ kind: z.enum(["decision", "knowledge"]), text: z.string().min(1).max(8000) }),
]);
type Value = z.infer<typeof content>;
export const eventSchema = z
  .strictObject({
    revision: z.uuid(),
    origin: z.uuid(),
    author: z.string().max(200),
    at: z.iso.datetime(),
    parents: z.array(z.uuid()),
    kind: categories,
    id: z.uuid().or(z.literal("summary")),
    value: content.nullable(),
  })
  .refine((e) => (e.kind === "summary") === (e.id === "summary") && (!e.value || e.kind === e.value.kind));
export type Change = z.infer<typeof eventSchema>;
export const now = () => new Date().toISOString();
export function linkFor(project: string) {
  return sqlite.query<Link, [string]>("SELECT * FROM brain_links WHERE project=?").get(project);
}
export function allowed(link: Link, kind: Kind) {
  return (JSON.parse(link.categories) as string[]).includes(kind);
}
export function check(condition: unknown, message: string, status = 409): asserts condition {
  if (!condition) throw new ProjectError(message, status);
}

function unsafeText(text: string) {
  return (
    redactSecrets(text) !== text ||
    /••••|-----BEGIN .*PRIVATE KEY|(?:^|[\s"'=(])(?:\/|~\/|[A-Za-z]:[\\/]|\\\\)|(?:^|\n)\s*\$\s|:\/\/[^\s/]+@/m.test(
      text,
    )
  );
}
export function unsafe(value: unknown): boolean {
  if (typeof value === "string") return unsafeText(value);
  if (!value || typeof value !== "object") return false;
  return Object.values(value).some(unsafe);
}
export function shareable(e: Change) {
  if (unsafe(e.author) || unsafe(e.value)) return false;
  return e.value?.kind !== "handoff" || e.value.files.every((f) => !f.split(/[\\/]/).includes(".."));
}

export function history(project: string, brain: string, item: string) {
  return sqlite
    .query<{ payload: string }, string[]>(
      "SELECT payload FROM brain_events WHERE project=? AND brain=? AND item=? ORDER BY seq",
    )
    .all(project, brain, item)
    .map((row) => JSON.parse(row.payload) as Change);
}

// Competing tips keep the newest common ancestor visible until an operator resolves them.
export function versions(events: Change[]) {
  const parents = new Set(events.flatMap((e) => e.parents));
  const tips = events.filter((e) => !parents.has(e.revision));
  // Independently seeded copies of identical data already agree.
  if (tips.length > 1 && !isConflict(tips)) {
    return { tips, current: [...tips].sort((a, b) => a.revision.localeCompare(b.revision))[0] };
  }
  if (tips.length < 2) return { tips, current: tips[0] as Change | undefined };
  const ancestors = tips.map((t) => new Set([t.revision]));
  for (const event of [...events].reverse()) {
    if (ancestors.every((set) => set.has(event.revision))) return { tips, current: event };
    for (const set of ancestors)
      if (set.has(event.revision)) {
        for (const parent of event.parents) set.add(parent);
      }
  }
  return { tips, current: undefined };
}

function isConflict(tips: Change[]) {
  return tips.length > 1 && tips.some((t) => JSON.stringify(t.value) !== JSON.stringify(tips[0].value));
}

export function itemKey(kind: Kind, id: string) {
  return kind + ":" + id;
}

function projectValue(project: string, event: Change, current?: Change) {
  const { id, kind } = event;
  const value = current?.value;
  const author = current?.author ?? event.author;
  const at = current?.at ?? event.at;
  if (kind === "summary") {
    sqlite.run("UPDATE projects SET summary=?,summary_updated_by=?,summary_updated_at=?,updated_at=? WHERE id=?", [
      value?.kind === "summary" ? value.text : "",
      author,
      at,
      at,
      project,
    ]);
  } else if (kind === "todo") {
    if (value?.kind !== "todo")
      return sqlite.run("DELETE FROM project_todos WHERE project_id=? AND id=?", [project, id]);
    sqlite.run(
      `INSERT INTO project_todos(id,project_id,title,status,position,updated_by,created_at,updated_at)
      VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET title=excluded.title,status=excluded.status,
      position=excluded.position,updated_by=excluded.updated_by,updated_at=excluded.updated_at
      WHERE project_id=excluded.project_id`,
      [id, project, value.title, value.status, value.position, author, at, at],
    );
    check(
      sqlite.query("SELECT id FROM project_todos WHERE id=? AND project_id=?").get(id, project),
      "ID tugas sudah dipakai",
    );
  } else if (kind === "handoff") {
    if (value?.kind !== "handoff")
      return sqlite.run("DELETE FROM project_notes WHERE project_id=? AND id=? AND kind='handoff'", [project, id]);
    sqlite.run(
      `INSERT INTO project_notes(id,project_id,kind,agent,summary,done,next,files,pinned,created_at,updated_at)
      VALUES(?,?,'handoff',?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET summary=excluded.summary,
      done=excluded.done,next=excluded.next,files=excluded.files,pinned=excluded.pinned,updated_at=excluded.updated_at
      WHERE project_id=excluded.project_id AND kind='handoff'`,
      [
        id,
        project,
        author,
        value.summary,
        JSON.stringify(value.done),
        JSON.stringify(value.next),
        JSON.stringify(value.files),
        Number(value.pinned),
        at,
        at,
      ],
    );
    check(
      sqlite.query("SELECT id FROM project_notes WHERE id=? AND project_id=? AND kind='handoff'").get(id, project),
      "ID catatan sudah dipakai",
    );
  } else if (value && (value.kind === "decision" || value.kind === "knowledge")) {
    sqlite.run(
      "INSERT OR REPLACE INTO brain_memory(project,id,kind,content,revision,author,updated,title,status) VALUES(?,?,?,?,?,?,?,?,?)",
      [project, id, kind, value.text, current!.revision, author, at, parsed(value.text).title, parsed(value.text).status],
    );
  } else {
    sqlite.run("DELETE FROM brain_memory WHERE project=? AND id=? AND kind=?", [project, id, kind]);
  }
}

export function append(project: string, brain: string, event: Change, pending: boolean, imported = false) {
  const item = itemKey(event.kind, event.id);
  const events = history(project, brain, item);
  const existing = events.find((e) => e.revision === event.revision);
  if (existing) {
    check(JSON.stringify(existing) === JSON.stringify(event), "Revisi berbeda");
    return;
  }
  check(
    event.parents.every((p) => events.some((e) => e.revision === p)),
    "Versi dasar belum tersedia",
  );
  check(event.value || event.parents.length, "Penghapusan tanpa versi dasar");
  sqlite.run("INSERT INTO brain_events(project,brain,item,revision,payload,pending) VALUES(?,?,?,?,?,?)", [
    project,
    brain,
    item,
    event.revision,
    JSON.stringify(event),
    Number(pending),
  ]);
  if (imported || event.kind === "decision" || event.kind === "knowledge") {
    projectValue(project, event, versions([...events, event]).current);
  }
}

export function commit(
  project: string,
  kind: Kind,
  id: string,
  value: Value | null,
  author: string,
  expected?: string[],
  resolving = false,
) {
  const link = linkFor(project);
  const shared = link && link.state !== "disconnecting" && allowed(link, kind);
  const brain = shared ? link.brain : "local";
  const { tips } = versions(history(project, brain, itemKey(kind, id)));
  const parents = tips.map((e) => e.revision).sort();
  if (expected)
    check(JSON.stringify([...expected].sort()) === JSON.stringify(parents), "Revisi berubah, tinjau ulang");
  check(resolving === isConflict(tips), "Periksa konflik terlebih dahulu");
  if (!value && !parents.length) return;
  const event = eventSchema.parse({
    revision: crypto.randomUUID(),
    origin: link?.replica ?? project,
    author,
    at: now(),
    parents,
    kind,
    id,
    value,
  });
  if (shared) check(shareable(event), "Data sensitif atau path absolut. Tinjau isi sebelum berbagi.", 422);
  append(project, brain, event, !!shared && link.mode === "replica", resolving);
  emitBrainChange({ project, brain, origin: event.origin, source: "local" });
  return event.revision;
}

export function conflicts(link: Link) {
  // Only items with two or more tips (revisions nobody builds on) can conflict,
  // so the full history is read for those items alone.
  const rows = sqlite
    .query<{ item: string }, string[]>(
      `SELECT e.item FROM brain_events e
       WHERE e.project=? AND e.brain=? AND NOT EXISTS (
         SELECT 1 FROM brain_events c, json_each(c.payload, '$.parents') p
         WHERE c.project=e.project AND c.brain=e.brain AND c.item=e.item AND p.value=e.revision)
       GROUP BY e.item HAVING count(*)>1`,
    )
    .all(link.project, link.brain);
  return rows.flatMap(({ item }) => {
    const { tips, current } = versions(history(link.project, link.brain, item));
    return isConflict(tips) ? [{ item, base: current ?? null, tips }] : [];
  });
}
