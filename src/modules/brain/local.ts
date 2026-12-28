import { ambiguousFiles } from "../projects/paths";
import { searchProject, similarEntries, type SearchHit } from "../projects/search";
import { composeMemory, deriveTitle, MEMORY_STATUSES, parseMemory, TITLE_MAX, type MemoryStatus } from "./memory-format";
import { sqlite } from "../../control-plane/db";
import { allowed, categories, check, commit, conflicts, itemKey, linkFor, unsafe, type Kind } from "./journal";
import { redactSecrets } from "./shared";
import { z } from "zod";

export const selection = z
  .array(categories)
  .min(1)
  .max(5)
  .transform((values) => [...new Set(values)].sort());
type Entry = {
  id: string;
  kind: "knowledge" | "decision";
  content: string;
  revision: string;
  author: string;
  updated: string;
  title: string;
  status: MemoryStatus;
};
const COLUMNS = "id,kind,title,status,content,revision,author,updated";
/** Active entries first, then the newest. */
const byStatus = (a: Entry, b: Entry) => Number(b.status === "active") - Number(a.status === "active");

export function search(project: string, query = "", kind?: Kind, limit = 20): (Entry & { snippet?: string; score?: number })[] {
  if (!query.trim()) {
    return sqlite
      .query<Entry, (string | number | null)[]>(
        `SELECT ${COLUMNS} FROM brain_memory
      WHERE project=? AND (? IS NULL OR kind=?) ORDER BY status='active' DESC, updated DESC LIMIT ?`,
      )
      .all(project, kind ?? null, kind ?? null, limit);
  }
  // Ranked full-text search (all words, prefix match); see projects/search.ts.
  const hits = searchProject(project, query, kind ? [kind as "decision" | "knowledge"] : ["decision", "knowledge"], limit);
  if (!hits.length) return [];
  const rows = sqlite
    .query<Entry, string[]>(`SELECT ${COLUMNS} FROM brain_memory WHERE project=? AND id IN (${hits.map(() => "?").join(",")})`)
    .all(project, ...hits.map((hit) => hit.id));
  const byId = new Map(rows.map((row) => [row.id, row]));
  return hits
    .flatMap((hit) => {
      const row = byId.get(hit.id);
      return row ? [{ ...row, snippet: hit.snippet, score: hit.score }] : [];
    })
    .sort(byStatus);
}

export const memoryInput = z.object({
  kind: z.enum(["knowledge", "decision"]),
  id: z.uuid().optional(),
  revision: z.uuid().optional(),
  /** One line. Defaults to the text's first line when the entry is new. */
  title: z.string().trim().min(1).max(TITLE_MAX).regex(/^[^\n]+$/, "Judul satu baris").optional(),
  /** Body. null deletes the entry; omitted on an edit keeps the current body. */
  text: z.string().trim().min(1).max(7600).nullable().optional(),
  status: z.enum(MEMORY_STATUSES as [MemoryStatus, ...MemoryStatus[]]).optional(),
  /** The entry that replaces this one, with status superseded. */
  supersededBy: z.uuid().optional(),
});

export function writeMemory(project: string, input: z.infer<typeof memoryInput>, author: string) {
  return sqlite.transaction(() => {
    const id = input.id ?? crypto.randomUUID();
    let current: ReturnType<typeof parseMemory> | null = null;
    if (input.id) {
      const row = sqlite
        .query<Entry, string[]>("SELECT * FROM brain_memory WHERE project=? AND id=? AND kind=?")
        .get(project, id, input.kind);
      check(row && row.revision === input.revision, "Versi memori tidak sesuai");
      current = parseMemory(row.content);
    } else check(input.text, "Teks wajib diisi", 400);
    if (input.text === null) {
      return { id, revision: commit(project, input.kind, id, null, author), deleted: true };
    }
    if (input.supersededBy) {
      check(input.supersededBy !== id, "Entri tidak bisa menggantikan dirinya sendiri", 400);
      check(
        sqlite.query("SELECT 1 FROM brain_memory WHERE project=? AND id=?").get(project, input.supersededBy),
        "Entri pengganti tidak ditemukan",
        404,
      );
    }
    // Text written with its own "# Title" header is taken apart, so the header is never doubled.
    const given = input.text ? parseMemory(redactSecrets(input.text)) : null;
    const status: MemoryStatus =
      input.status ?? (input.supersededBy ? "superseded" : given?.hasStatus ? given.status : current?.status ?? "active");
    const parts = {
      title: input.title ? redactSecrets(input.title) : given?.hasTitle ? given.title : current?.title ?? deriveTitle(given!.body),
      status,
      supersededBy:
        status === "superseded" ? input.supersededBy ?? (given?.hasStatus ? given.supersededBy : current?.supersededBy) : undefined,
      body: given?.body ?? current!.body,
    };
    check(parts.body, "Teks wajib diisi", 400);
    const text = composeMemory(parts);
    check(text.length <= 8000, "Memori terlalu panjang (maks. 8000 karakter)", 400);
    // Entries that already cover the same ground, so the agent can edit one instead of adding a near-duplicate.
    const similar: SearchHit[] = input.id ? [] : similarEntries(project, parts.title + " " + parts.body, [input.kind], 3);
    const revision = commit(project, input.kind, id, { kind: input.kind, text }, author);
    return {
      id,
      revision,
      title: parts.title,
      status: parts.status,
      ...(similar.length
        ? {
            similar: similar.map((hit) => ({ id: hit.id, title: hit.title, snippet: hit.snippet })),
            hint: "Entri mirip sudah ada. Kalau isinya sama, edit entri itu (id + revision) atau tandai yang lama status superseded, supersededBy id baru.",
          }
        : {}),
    };
  })();
}

type Task = {
  id: string;
  title: string;
  status: "pending" | "in_progress" | "completed";
  position: number;
  updated_by: string;
};
type Note = { id: string; summary: string; done: string; next: string; files: string; pinned: number; agent: string };
export function capture(project: string, kind: Kind, id: string, author: string) {
  const link = linkFor(project);
  if (!link || !allowed(link, kind) || link.state === "disconnecting") return;
  if (kind === "summary") {
    const row = sqlite.query<{ summary: string }, string[]>("SELECT summary FROM projects WHERE id=?").get(project)!;
    return commit(project, kind, id, { kind, text: row.summary }, author);
  }
  if (kind === "todo") {
    const row = sqlite
      .query<Task, string[]>("SELECT * FROM project_todos WHERE project_id=? AND id=?")
      .get(project, id);
    return commit(
      project,
      kind,
      id,
      row ? { kind, title: row.title, status: row.status, position: row.position } : null,
      author,
    );
  }
  if (kind === "handoff") {
    const row = sqlite
      .query<Note, string[]>("SELECT * FROM project_notes WHERE project_id=? AND id=? AND kind='handoff'")
      .get(project, id);
    if (row) check(!ambiguousFiles(project, JSON.parse(row.files)), "Referensi file di luar proyek", 422);
    return commit(
      project,
      kind,
      id,
      row
        ? {
            kind,
            summary: row.summary,
            done: JSON.parse(row.done),
            next: JSON.parse(row.next),
            files: JSON.parse(row.files),
            pinned: !!row.pinned,
          }
        : null,
      author,
    );
  }
}

export function inventory(project: string, kinds: Kind[], seed = false) {
  const selected: { kind: Kind; id: string; author: string; data: unknown; ambiguous?: boolean }[] = [];
  const row = sqlite
    .query<{ summary: string; summary_updated_by: string }, string[]>("SELECT * FROM projects WHERE id=?")
    .get(project)!;
  if (kinds.includes("summary") && row.summary)
    selected.push({ kind: "summary", id: "summary", author: row.summary_updated_by || "Console", data: row.summary });
  if (kinds.includes("todo"))
    for (const t of sqlite.query<Task, string[]>("SELECT * FROM project_todos WHERE project_id=?").all(project)) {
      selected.push({ kind: "todo", id: t.id, author: t.updated_by || "Console", data: t.title });
    }
  if (kinds.includes("handoff"))
    for (const n of sqlite
      .query<Note, string[]>("SELECT * FROM project_notes WHERE project_id=? AND kind='handoff'")
      .all(project)) {
      selected.push({
        kind: "handoff",
        id: n.id,
        author: n.agent,
        ambiguous: ambiguousFiles(project, JSON.parse(n.files)),
        data: [n.summary, ...JSON.parse(n.done), ...JSON.parse(n.next), ...JSON.parse(n.files)],
      });
    }
  for (const entry of search(project, "", undefined, -1))
    if (kinds.includes(entry.kind)) {
      selected.push({ kind: entry.kind, id: entry.id, author: entry.author, data: entry.content });
    }
  const blocked: string[] = [];
  const counts: Record<string, number> = {};
  for (const { kind, id, author, data, ambiguous } of selected) {
    if (
      ambiguous ||
      unsafe([author, data]) ||
      (Array.isArray(data) && data.some((s) => /(^|[\\/])\.\.([\\/]|$)/.test(s)))
    ) {
      blocked.push(itemKey(kind, id));
      continue;
    }
    counts[kind] = (counts[kind] ?? 0) + 1;
    if (!seed) continue;
    if (kind === "decision" || kind === "knowledge") commit(project, kind, id, { kind, text: String(data) }, author);
    else capture(project, kind, id, author);
  }
  return { counts, blocked, summary: kinds.includes("summary") && !unsafe(row.summary) ? row.summary : undefined };
}

export function status(project: string) {
  const link = linkFor(project);
  if (!link) return { protocol: 1, mode: "local", pending: 0, conflicts: 0 };
  const { credential, checkpoint, ...visible } = link;
  const pending = sqlite
    .query<{ total: number }, string[]>(
      "SELECT count(*) total FROM brain_events WHERE project=? AND brain=? AND pending=1",
    )
    .get(project, link.brain)!.total;
  return {
    ...visible,
    protocol: 1,
    categories: JSON.parse(link.categories),
    pending,
    conflicts: conflicts(link).length,
  };
}

const INDEX_LIMIT = 300;
export function memoryIndex(project: string) {
  const rows = sqlite
    .query<{ id: string; kind: string; title: string; updated: string }, [string, number]>(
      "SELECT id,kind,title,updated FROM brain_memory WHERE project=? AND status='active' ORDER BY kind, updated DESC LIMIT ?",
    )
    .all(project, INDEX_LIMIT + 1);
  const inactive = (sqlite.query<{ n: number }, [string]>("SELECT count(*) n FROM brain_memory WHERE project=? AND status<>'active'").get(project)?.n) ?? 0;
  return {
    entries: rows.slice(0, INDEX_LIMIT).map((row) => ({ id: row.id, kind: row.kind, title: row.title, updated: row.updated.slice(0, 10) })),
    ...(rows.length > INDEX_LIMIT ? { truncated: true } : {}),
    ...(inactive ? { inactive, hint: "Entri usang/digantikan tidak didaftar; cari dengan project_memory atau project_search." } : {}),
  };
}

export function context(project: string) {
  const { mode, pending, conflicts: count, ...info } = status(project);
  const link = linkFor(project);
  const recentOrigins = link
    ? sqlite
        .query(
          "SELECT item,json_extract(payload,'$.origin') origin FROM brain_events WHERE project=? AND brain=? ORDER BY seq DESC LIMIT 5",
        )
        .all(project, link.brain)
    : [];
  return {
    recentOrigins,
    mode,
    pending,
    conflicts: count,
    ...("synced" in info ? { synced: info.synced, state: info.state } : {}),
    // Every active entry by title, so an agent sees what is known before searching or adding.
    memoryIndex: memoryIndex(project),
    // The newest decisions in full: the ones most likely to matter for the next change.
    decisions: sqlite
      .query<Entry, [string]>(`SELECT ${COLUMNS} FROM brain_memory WHERE project=? AND kind='decision' AND status='active' ORDER BY updated DESC LIMIT 5`)
      .all(project)
      .map((d) => ({ id: d.id, title: d.title, content: parseMemory(d.content).body.slice(0, 1500), revision: d.revision, author: d.author, updated: d.updated })),
  };
}
