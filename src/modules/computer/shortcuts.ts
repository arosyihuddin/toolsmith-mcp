import { eq } from "drizzle-orm";
import { db } from "../../control-plane/db";
import { keyboardShortcuts } from "../../control-plane/db/schema";
import { parseShortcut } from "./linux/keyboard";

/** Saved, named keyboard shortcuts. Managed from the Console; agents only list and run them. */

export class ShortcutError extends Error {
  constructor(message: string, readonly status = 400) { super(message); }
}

function cleanName(value: unknown): string {
  const name = typeof value === "string" ? value.trim() : "";
  if (!name || name.length > 64 || /[\u0000-\u001f\u007f]/.test(name)) throw new ShortcutError("Nama shortcut wajib diisi, maksimal 64 karakter.");
  return name;
}

/** Only combinations the keyboard backends accept may be stored. */
function cleanKeys(value: unknown): string {
  const keys = typeof value === "string" ? value.trim().toLowerCase().replace(/\s*\+\s*/g, "+") : "";
  // A trailing "++" means the "+" key itself; any other empty part is a typo.
  if (!keys || keys.length > 64 || keys.replace(/\+\+$/, "+plus").split("+").some((part) => !part)) {
    throw new ShortcutError("Kombinasi tombol tidak valid. Contoh: super+enter.");
  }
  try { parseShortcut(keys); }
  catch (error) { throw new ShortcutError(error instanceof Error ? error.message : String(error)); }
  return keys;
}

export function listShortcuts() {
  return db.select().from(keyboardShortcuts).orderBy(keyboardShortcuts.name).all();
}

/** Names are matched without regard to case. */
export function findShortcut(name: string) {
  const wanted = name.trim().toLowerCase();
  return listShortcuts().find((item) => item.name.toLowerCase() === wanted) ?? null;
}

function assertFree(name: string, ownId?: string) {
  const other = findShortcut(name);
  if (other && other.id !== ownId) throw new ShortcutError("Nama shortcut sudah dipakai.", 409);
}

export function createShortcut(input: { name?: unknown; keys?: unknown }) {
  const name = cleanName(input.name);
  const keys = cleanKeys(input.keys);
  assertFree(name);
  const timestamp = new Date().toISOString();
  const row = { id: crypto.randomUUID(), name, keys, createdAt: timestamp, updatedAt: timestamp };
  db.insert(keyboardShortcuts).values(row).run();
  return row;
}

export function updateShortcut(id: string, patch: { name?: unknown; keys?: unknown }) {
  const current = db.select().from(keyboardShortcuts).where(eq(keyboardShortcuts.id, id)).get();
  if (!current) throw new ShortcutError("Shortcut tidak ditemukan.", 404);
  const next = {
    ...current,
    name: patch.name === undefined ? current.name : cleanName(patch.name),
    keys: patch.keys === undefined ? current.keys : cleanKeys(patch.keys),
    updatedAt: new Date().toISOString(),
  };
  assertFree(next.name, id);
  db.update(keyboardShortcuts).set(next).where(eq(keyboardShortcuts.id, id)).run();
  return next;
}

export function deleteShortcut(id: string) {
  const current = db.select().from(keyboardShortcuts).where(eq(keyboardShortcuts.id, id)).get();
  if (!current) throw new ShortcutError("Shortcut tidak ditemukan.", 404);
  db.delete(keyboardShortcuts).where(eq(keyboardShortcuts.id, id)).run();
}
