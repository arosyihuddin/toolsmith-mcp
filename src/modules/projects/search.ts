/**
 * Full-text search over a project's shared context (SQLite FTS5, see
 * migration 0007_project_search): memory entries, handoffs, todos and the
 * summary. Words match on their start ("poll" finds "polling"), every word
 * must appear, results are ranked with titles weighted above bodies.
 */
import { sqlite } from "../../control-plane/db";

export type SearchKind = "decision" | "knowledge" | "handoff" | "todo" | "summary";
export const SEARCH_KINDS: SearchKind[] = ["decision", "knowledge", "handoff", "todo", "summary"];

export interface SearchHit {
  kind: SearchKind;
  /** Memory id, note id, todo id, or the project id for the summary. */
  id: string;
  title: string;
  /** The matching part, with matches wrapped in «…». */
  snippet: string;
  score: number;
  /** Memory: active | stale | superseded. Todo: its status. Handoff: handoff | auto. */
  state: string;
}

/**
 * Turn free text into a safe FTS5 query: each word becomes a quoted prefix
 * term, so punctuation or FTS syntax in the input can never break the query.
 */
export function ftsQuery(text: string): string {
  const words = text.toLowerCase().match(/[\p{L}\p{N}_]+/gu) ?? [];
  return [...new Set(words)].slice(0, 12).map((word) => `"${word}"*`).join(" ");
}

/** Like ftsQuery, but any word may match: for finding entries similar to new text. */
function anyWordQuery(text: string): string {
  const words = (text.toLowerCase().match(/[\p{L}\p{N}_]{4,}/gu) ?? []).filter((word) => !STOP.has(word));
  return [...new Set(words)].slice(0, 16).map((word) => `"${word}"`).join(" OR ");
}
const STOP = new Set(["yang", "untuk", "dengan", "dari", "pada", "atau", "akan", "juga", "this", "that", "with", "from", "have", "will", "when", "into", "sudah", "belum", "tidak", "bisa", "harus", "karena"]);

export function searchProject(project: string, query: string, kinds: SearchKind[] = SEARCH_KINDS, limit = 20): SearchHit[] {
  const match = ftsQuery(query);
  if (!match) return [];
  return run(project, match, kinds, limit);
}

/** Entries of the same kinds that share notable words with `text`, best first. */
export function similarEntries(project: string, text: string, kinds: SearchKind[], limit = 3, exclude?: string): SearchHit[] {
  const match = anyWordQuery(text);
  if (!match) return [];
  return run(project, match, kinds, limit + 6)
    .filter((hit) => hit.id !== exclude && hit.state === "active")
    .slice(0, limit);
}

function run(project: string, match: string, kinds: SearchKind[], limit: number): SearchHit[] {
  const wanted = kinds.filter((kind) => SEARCH_KINDS.includes(kind));
  if (!wanted.length) return [];
  try {
    return sqlite
      .query<{ kind: SearchKind; ref: string; state: string; title: string; snippet: string; score: number }, (string | number)[]>(
        `SELECT kind, ref, state, title, snippet(project_search, -1, '«', '»', '…', 24) AS snippet,
                bm25(project_search, 0, 0, 0, 0, 4.0, 1.0) AS score
           FROM project_search
          WHERE project_search MATCH ? AND project = ? AND kind IN (${wanted.map(() => "?").join(",")})
          ORDER BY score LIMIT ?`,
      )
      .all(match, project, ...wanted, Math.min(Math.max(limit, 1), 50))
      .map((row) => ({ kind: row.kind, id: row.ref, title: shorten(row.title), snippet: row.snippet, score: Math.round(-row.score * 100) / 100, state: row.state }));
  } catch {
    // An unusual query the tokenizer still rejects: no results rather than an error.
    return [];
  }
}

const shorten = (text: string) => (text.length > 140 ? text.slice(0, 139).trimEnd() + "…" : text);
