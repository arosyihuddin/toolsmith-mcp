import type { BrowserCaller } from "./types";

const MAX_TEXT = 80;
const MAX_HTTPS_ICON = 2_048;
const MAX_DATA_ICON = 96 * 1024;

type ClientIcon = { src?: unknown; mimeType?: unknown; sizes?: unknown };
type ClientInfo = { name?: unknown; title?: unknown; version?: unknown; icons?: unknown } | undefined;

function text(value: unknown): string | undefined {
  if (typeof value !== "string") return undefined;
  // Strip control characters; the extension renders this as plain text.
  const clean = value.replace(/[\u0000-\u001f\u007f]/g, "").trim();
  return clean ? clean.slice(0, MAX_TEXT) : undefined;
}

/** Only https URLs and raster/SVG data URLs; anything else is dropped. */
function safeIcon(icon: ClientIcon): string | undefined {
  if (typeof icon.src !== "string") return undefined;
  const src = icon.src.trim();
  if (/^data:image\/(png|jpeg|webp|gif|svg\+xml);base64,[A-Za-z0-9+/=]+$/i.test(src)) {
    return src.length <= MAX_DATA_ICON ? src : undefined;
  }
  try {
    const url = new URL(src);
    if (url.protocol === "https:" && !url.username && !url.password && src.length <= MAX_HTTPS_ICON) return url.href;
  } catch {
    // Not a URL.
  }
  return undefined;
}

/**
 * Display identity for the browser overlay, from the MCP client's
 * `initialize` clientInfo (name, title, version, icons). Untrusted input:
 * everything is length-capped and icons are limited to https/data:image.
 */
export function browserCallerFromClientInfo(info: ClientInfo): BrowserCaller | undefined {
  const name = text(info?.name);
  if (!name) return undefined;
  const caller: BrowserCaller = { name };
  const title = text(info?.title);
  const version = text(info?.version);
  if (title) caller.title = title;
  if (version) caller.version = version;
  const icons = Array.isArray(info?.icons) ? (info!.icons as ClientIcon[]) : [];
  // Prefer square-ish small icons; otherwise the first usable one.
  const ordered = [...icons].sort((a, b) => Number(/svg/.test(String(b.mimeType))) - Number(/svg/.test(String(a.mimeType))));
  for (const icon of ordered) {
    const src = safeIcon(icon);
    if (src) {
      caller.icon = src;
      break;
    }
  }
  return caller;
}
