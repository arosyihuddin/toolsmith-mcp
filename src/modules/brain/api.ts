import { z } from "zod";
import { sqlite } from "../../control-plane/db";
import { ambiguousFiles } from "../projects/paths";
import { getProject, listActivity } from "../projects/store";
import { allowed, categories, check, commit, conflicts, content, history, itemKey, linkFor } from "./journal";
import { inventory, memoryInput, search, selection, status, writeMemory } from "./local";
import { audit, createLink, invite, peerRevoked } from "./hub";
import { disconnect, join, pairing, preview, recover, sync } from "./replica";
import { ProjectError } from "./shared";

const item = z.object({ kind: categories, id: z.uuid().or(z.literal("summary")) });
const resolution = item.extend({ parents: z.array(z.uuid()).min(2), value: content.nullable() });

function read(project: string, action: string, params: URLSearchParams) {
  const link = linkFor(project);
  switch (action) {
    case "status":
      return status(project);
    case "memory":
      return { items: search(project, params.get("q") ?? "") };
    case "archives":
      return {
        items: sqlite
          .query("SELECT brain,count(*) AS total FROM brain_events WHERE project=? AND brain<>? GROUP BY brain")
          .all(project, link?.brain ?? ""),
      };
    case "history": {
      const { kind, id } = item.parse(Object.fromEntries(params));
      const brain = params.get("archive") ?? (link && allowed(link, kind) ? link.brain : "local");
      return { events: history(project, brain, itemKey(kind, id)) };
    }
    case "conflicts":
      return { items: link ? conflicts(link) : [] };
    case "peers":
      return {
        items: sqlite
          .query("SELECT replica,revoked FROM brain_peers WHERE project=? AND replica IS NOT NULL")
          .all(project),
      };
    case "pending":
      return {
        items: link
          ? sqlite
              .query("SELECT item,revision FROM brain_events WHERE project=? AND brain=? AND pending=1 ORDER BY seq")
              .all(project, link.brain)
          : [],
      };
    case "review": {
      const notes = sqlite
        .query<{ id: string; files: string }, string[]>("SELECT id,files FROM project_notes WHERE project_id=?")
        .all(project);
      return {
        root: getProject(project).root,
        notes: notes.filter((note) => ambiguousFiles(project, JSON.parse(note.files))).map((note) => note.id),
        activity: listActivity(project, 100).filter((a) => a.path && ambiguousFiles(project, [a.path])),
      };
    }
    default:
      throw new ProjectError("Tidak ditemukan", 404);
  }
}

async function write(project: string, action: string, body: Record<string, unknown>) {
  if (action === "memory") return writeMemory(project, memoryInput.parse(body), "Console");
  if (action === "preview") {
    const kinds = selection.parse(body.categories);
    return body.endpoint ? preview(project, pairing.parse(body)) : { local: inventory(project, kinds) };
  }
  if (action === "hub") {
    const input = z.object({ confirm: z.literal(true), categories: selection }).parse(body);
    const snapshot = createLink(project, crypto.randomUUID(), crypto.randomUUID(), input.categories);
    return { ...status(project), snapshot };
  }
  if (action === "join") return join(project, pairing.extend({ confirm: z.literal(true) }).parse(body));
  const link = linkFor(project);
  check(link, "Brain belum terhubung");
  switch (action) {
    case "invite":
      return invite(link);
    case "recover":
      check(body.confirm === true, "Konfirmasi pemulihan diperlukan", 400);
      return recover(link);
    case "retry":
      return sync(project);
    case "disconnect":
      return disconnect(link, body.keepPending === true);
    case "revoke": {
      check(link.mode === "hub", "Khusus hub");
      const replica = z.uuid().parse(body.replica);
      const result = sqlite.run("UPDATE brain_peers SET revoked=1 WHERE project=? AND replica=?", [project, replica]);
      check(result.changes, "Replika tidak ditemukan", 404);
      audit(project, "brain_revoke", replica);
      peerRevoked(replica);
      return { revoked: true };
    }
    case "resolve": {
      const input = resolution.parse(body);
      check(allowed(link, input.kind), "Kategori tidak diizinkan", 403);
      const revision = sqlite.transaction(() => {
        const result = commit(project, input.kind, input.id, input.value, "Console", input.parents, true);
        audit(project, "brain_resolve", input.id);
        return result;
      })();
      return { revision };
    }
    default:
      throw new ProjectError("Tidak ditemukan", 404);
  }
}

export async function brainApi(request: Request, url: URL, project: string, action: string) {
  const json = (body: unknown, status = 200) =>
    Response.json(body, { status, headers: { "cache-control": "no-store" } });
  try {
    getProject(project);
    if (request.method === "GET") return json(read(project, action, url.searchParams));
    check(request.method === "POST", "Metode ditolak", 405);
    const body = z.record(z.string(), z.unknown()).parse(JSON.parse((await request.text()) || "{}"));
    return json(await write(project, action, body));
  } catch (error) {
    if (error instanceof ProjectError) return json({ error: error.message }, error.status);
    if (error instanceof z.ZodError || error instanceof SyntaxError)
      return json({ error: "Input Brain tidak valid" }, 400);
    return json({ error: "Operasi Brain gagal" }, 500);
  }
}
