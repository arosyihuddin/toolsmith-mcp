import { basename, relative, resolve, sep } from "node:path";
import { config } from "../../../lib/config";
import { readRegularFileWithinRoot } from "../../../lib/secure-filesystem";
import { resolveWorkspacePath } from "../../../lib/workspace-path";

/**
 * Files for browser_upload_file. Only regular files inside the workspace
 * can be sent to a website, never secrets or Toolsmith's own data, and the
 * tool always asks for approval (see ALWAYS_ASK_TOOLS in permissions.ts).
 */
export const UPLOAD_MAX_FILES = 10;
export const UPLOAD_MAX_FILE_BYTES = 10 * 1024 * 1024;
export const UPLOAD_MAX_TOTAL_BYTES = 25 * 1024 * 1024;

// Path segments that never leave the machine, wherever they sit.
const BLOCKED_SEGMENTS = new Set([
  ".git", ".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".toolsmith", ".config",
]);
// File names that hold credentials.
const BLOCKED_NAMES: RegExp[] = [
  /^\.env(\..*)?$/i,
  /^id_(rsa|dsa|ecdsa|ed25519)(\.pub)?$/i,
  /\.(pem|key|p12|pfx|jks|keystore|kdbx|gpg|asc)$/i,
  /^\.(npmrc|pypirc|netrc|pgpass|git-credentials)$/i,
  /^credentials(\.json)?$/i,
  /^config\.ya?ml$/i,
  /\.(db|sqlite|sqlite3)(-wal|-shm)?$/i,
];

export type UploadFile = { name: string; mimeType: string; size: number; data: string };

function blockedReason(relativePath: string): string | null {
  const parts = relativePath.split(sep).filter(Boolean);
  for (const part of parts) {
    if (BLOCKED_SEGMENTS.has(part.toLowerCase())) return `folder '${part}' is never uploaded`;
  }
  const name = parts.at(-1) ?? "";
  if (BLOCKED_NAMES.some((pattern) => pattern.test(name))) return `'${name}' may hold secrets and is never uploaded`;
  return null;
}

function isInside(child: string, parent: string): boolean {
  const rel = relative(parent, child);
  return rel === "" || (!rel.startsWith("..") && !rel.startsWith(sep) && rel !== "..");
}

export async function loadUploadFiles(paths: string[], root = config.defaultCwd): Promise<UploadFile[]> {
  if (!paths.length) throw new Error("Give at least one file path.");
  if (paths.length > UPLOAD_MAX_FILES) throw new Error(`At most ${UPLOAD_MAX_FILES} files per upload.`);
  const workspace = resolve(root);
  const dataDir = process.env.TOOLSMITH_DATA_DIR ? resolve(process.env.TOOLSMITH_DATA_DIR) : null;
  const files: UploadFile[] = [];
  let total = 0;
  for (const input of paths) {
    const target = resolveWorkspacePath(input, workspace);
    if (!isInside(target, workspace)) throw new Error(`'${input}' is outside the workspace; only workspace files can be uploaded.`);
    if (dataDir && isInside(target, dataDir)) throw new Error(`'${input}' is Toolsmith data and is never uploaded.`);
    const reason = blockedReason(relative(workspace, target));
    if (reason) throw new Error(`Refusing to upload '${input}': ${reason}.`);
    // Rejects symlinks that leave the workspace and anything but a regular file.
    const bytes = await readRegularFileWithinRoot(target, workspace);
    if (bytes.byteLength > UPLOAD_MAX_FILE_BYTES) {
      throw new Error(`'${input}' is ${bytes.byteLength} bytes; the limit is ${UPLOAD_MAX_FILE_BYTES} per file.`);
    }
    total += bytes.byteLength;
    if (total > UPLOAD_MAX_TOTAL_BYTES) throw new Error(`These files add up to more than ${UPLOAD_MAX_TOTAL_BYTES} bytes.`);
    files.push({
      name: basename(target),
      mimeType: Bun.file(target).type.split(";")[0] || "application/octet-stream",
      size: bytes.byteLength,
      data: bytes.toString("base64"),
    });
  }
  return files;
}
