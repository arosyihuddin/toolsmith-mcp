import { createShortcut, deleteShortcut, listShortcuts, ShortcutError, updateShortcut } from "../computer/shortcuts";

const noStore = { "cache-control": "no-store" };

/** GET/POST /api/shortcuts, PATCH/DELETE /api/shortcuts/:id */
export async function handleShortcutsApi(request: Request, url: URL): Promise<Response | null> {
  const match = /^\/api\/shortcuts(?:\/([0-9a-f-]{36}))?$/.exec(url.pathname);
  if (!match) return null;
  const id = match[1];
  const method = request.method;
  const json = (data: unknown, status = 200) => Response.json(data, { status, headers: noStore });
  const body = async () => {
    const value = await request.json().catch(() => null);
    if (!value || typeof value !== "object") throw new ShortcutError("Body JSON tidak valid.");
    return value as { name?: unknown; keys?: unknown };
  };
  try {
    if (!id && method === "GET") return json({ shortcuts: listShortcuts() });
    if (!id && method === "POST") return json({ shortcut: createShortcut(await body()) }, 201);
    if (id && method === "PATCH") return json({ shortcut: updateShortcut(id, await body()) });
    if (id && method === "DELETE") { deleteShortcut(id); return json({ deleted: true }); }
    return json({ error: "Method not allowed" }, 405);
  } catch (error) {
    if (error instanceof ShortcutError) return json({ error: error.message }, error.status);
    throw error;
  }
}
