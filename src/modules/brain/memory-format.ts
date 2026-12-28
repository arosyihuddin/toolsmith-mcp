/**
 * Title and status of a memory entry live inside its text, as a short header:
 *
 *   # Brain sync is event-driven
 *   Status: superseded by 3f0c…   (only when not active)
 *
 *   Body…
 *
 * Brain events keep carrying plain `{ kind, text }`, so peers on an older
 * version still accept them and simply show the header as text. This version
 * parses the header into brain_memory.title / .status for listing and search.
 */
export type MemoryStatus = "active" | "stale" | "superseded";
export const MEMORY_STATUSES: MemoryStatus[] = ["active", "stale", "superseded"];

export interface MemoryParts {
  title: string;
  status: MemoryStatus;
  supersededBy?: string;
  body: string;
}

/** Which header parts the text spelled out itself (rather than defaults). */
export interface ParsedMemory extends MemoryParts {
  hasTitle: boolean;
  hasStatus: boolean;
}

const STATUS_LINE = /^status:\s*(active|stale|superseded)(?:\s+by\s+([0-9a-f-]{36}))?\s*$/i;
export const TITLE_MAX = 200;

/** A title for text written without one: its first line, without markdown, cut at a word. */
export function deriveTitle(text: string): string {
  const line = (text.trim().split("\n")[0] ?? "").replace(/^[#>*\-\s]+/, "").replace(/[*_`]/g, "").trim();
  if (line.length <= 100) return line || "Tanpa judul";
  const cut = line.slice(0, 100);
  const space = cut.lastIndexOf(" ");
  return (space > 60 ? cut.slice(0, space) : cut).trimEnd() + "…";
}

export function parseMemory(text: string): ParsedMemory {
  const lines = text.replace(/\r\n/g, "\n").split("\n");
  let index = 0;
  let title = "";
  if (/^# \S/.test(lines[0] ?? "")) {
    title = lines[0]!.slice(2).trim();
    index = 1;
  }
  let status: MemoryStatus = "active";
  let supersededBy: string | undefined;
  const match = (lines[index] ?? "").match(STATUS_LINE);
  if (match) {
    status = match[1]!.toLowerCase() as MemoryStatus;
    supersededBy = status === "superseded" ? match[2]?.toLowerCase() : undefined;
    index += 1;
  }
  const body = lines.slice(index).join("\n").trim();
  return {
    title: (title || deriveTitle(body)).slice(0, TITLE_MAX),
    status,
    ...(supersededBy ? { supersededBy } : {}),
    body,
    hasTitle: Boolean(title),
    hasStatus: Boolean(match),
  };
}

export function composeMemory(parts: MemoryParts): string {
  const title = parts.title.replace(/\s+/g, " ").trim().slice(0, TITLE_MAX);
  const status =
    parts.status === "active" ? "" : `Status: ${parts.status}${parts.status === "superseded" && parts.supersededBy ? ` by ${parts.supersededBy}` : ""}\n`;
  return `# ${title}\n${status}\n${parts.body.trim()}`;
}
