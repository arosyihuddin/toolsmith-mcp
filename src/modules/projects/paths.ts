import { existsSync, realpathSync, statSync } from "node:fs";
import { homedir } from "node:os";
import { basename, dirname, join, resolve, sep } from "node:path";
import { db } from "../../control-plane/db";
import { projects, type ProjectRow } from "../../control-plane/db/schema";

export const REPO_DOCS = ["AGENTS.md", "CLAUDE.md"];
// ---- paths -----------------------------------------------------------------
export function canonical(path: string): string {
  const absolute = resolve(path);
  try {
    return realpathSync(absolute);
  } catch {
    // Resolve the closest existing ancestor for a file about to be written.
    const parent = dirname(absolute);
    return parent === absolute ? absolute : join(canonical(parent), basename(absolute));
  }
}

export function within(path: string, root: string): boolean {
  return path === root || path.startsWith(root.endsWith(sep) ? root : root + sep);
}

/** Nearest folder above `path` that looks like a project root. */
export function detectRoot(path: string): string {
  let dir = canonical(path);
  try {
    if (existsSync(dir) && !statSync(dir).isDirectory()) dir = dirname(dir);
  } catch {
    /* keep as is */
  }
  const stop = new Set(["/", homedir()]);
  let documentRoot: string | undefined;
  for (let current = dir; ; current = dirname(current)) {
    if (stop.has(current)) break;
    if (existsSync(join(current, ".git"))) return current;
    if (!documentRoot && REPO_DOCS.some((name) => existsSync(join(current, name)))) documentRoot = current;
    if (dirname(current) === current) break;
  }
  return documentRoot ?? dir;
}

/** The registered project containing `path` (longest root wins). */
export function findProjectForPath(path: string): ProjectRow | null {
  const target = canonical(path);
  let best: ProjectRow | null = null;
  for (const row of db.select().from(projects).all()) {
    if (within(target, row.root) && (!best || row.root.length > best.root.length)) best = row;
  }
  if (best) {
    const root = detectRoot(target);
    if (root !== best.root && within(root, best.root) && existsSync(join(root, ".git"))) return null;
  }
  return best;
}

export function ambiguousFiles(project: string, files: string[]) {
  if (!files.length) return false;
  const root = db
    .select()
    .from(projects)
    .all()
    .find((row) => row.id === project)?.root;
  return !root || files.some((file) => findProjectForPath(resolve(root, file))?.id !== project);
}
