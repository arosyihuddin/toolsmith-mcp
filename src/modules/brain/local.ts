import { ambiguousFiles } from "../projects/paths";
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
};

export function search(project: string, query = "", kind?: Kind, limit = 20) {
  return sqlite
    .query<Entry, (string | number | null)[]>(
      `SELECT id,kind,content,revision,author,updated FROM brain_memory
    WHERE project=? AND (? IS NULL OR kind=?) AND instr(lower(content),lower(?))>0 ORDER BY updated DESC LIMIT ?`,
    )
    .all(project, kind ?? null, kind ?? null, query, limit);
}

export const memoryInput = z.object({
  kind: z.enum(["knowledge", "decision"]),
  id: z.uuid().optional(),
  revision: z.uuid().optional(),
  text: z.string().trim().min(1).max(8000).nullable(),
});

export function writeMemory(project: string, input: z.infer<typeof memoryInput>, author: string) {
  return sqlite.transaction(() => {
    const id = input.id ?? crypto.randomUUID();
    if (input.id) {
      const row = sqlite
        .query<Entry, string[]>("SELECT * FROM brain_memory WHERE project=? AND id=? AND kind=?")
        .get(project, id, input.kind);
      check(row && row.revision === input.revision, "Versi memori tidak sesuai");
    } else check(input.text, "Teks wajib diisi", 400);
    const value = input.text ? { kind: input.kind, text: redactSecrets(input.text) } : null;
    const revision = commit(project, input.kind, id, value, author);
    return { id, revision };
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
    decisions: search(project, "", "decision", 5).map((d) => ({ ...d, content: d.content.slice(0, 600) })),
    knowledge: search(project, "", "knowledge", 5).map((d) => ({ ...d, content: d.content.slice(0, 300) })),
  };
}
