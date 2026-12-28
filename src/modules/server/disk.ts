/**
 * Disk usage: mounted filesystems, Docker's share, and the largest folders of a
 * path on request. Read-only; `du` runs only when asked, with a time limit.
 */
import { dockerAvailable, dockerRequest } from "./docker";
import { run } from "./util";

export interface Filesystem {
  device: string;
  type: string;
  totalBytes: number;
  usedBytes: number;
  availableBytes: number;
  /** All mount points of this device (btrfs subvolumes and bind mounts share one). */
  mounts: string[];
  inodesTotal?: number;
  inodesUsed?: number;
}

export interface DockerDisk {
  images: { count: number; bytes: number; reclaimableBytes: number };
  containers: { count: number; bytes: number };
  volumes: { count: number; bytes: number; unusedCount: number };
  buildCache: { count: number; bytes: number; reclaimableBytes: number };
}

const VIRTUAL = /^(tmpfs|devtmpfs|devpts|proc|sysfs|cgroup2?|efivarfs|securityfs|debugfs|tracefs|configfs|fusectl|pstore|bpf|mqueue|hugetlbfs|autofs|binfmt_misc|ramfs|squashfs|overlay|nsfs|rpc_pipefs|fuse\..*|fuse)$/;

/** `df -PT -B1` output, without virtual and per-app filesystems, one entry per device. */
export function parseDf(text: string, inodes?: string): Filesystem[] {
  const byDevice = new Map<string, Filesystem>();
  const inodeByMount = new Map<string, { total: number; used: number }>();
  for (const line of (inodes ?? "").split("\n").slice(1)) {
    const parts = line.trim().split(/\s+/);
    if (parts.length >= 6) inodeByMount.set(parts.slice(5).join(" "), { total: Number(parts[1]), used: Number(parts[2]) });
  }
  for (const line of text.split("\n").slice(1)) {
    const parts = line.trim().split(/\s+/);
    if (parts.length < 7) continue;
    const [device, type, total, used, available] = parts as [string, string, string, string, string];
    const mount = parts.slice(6).join(" ");
    if (VIRTUAL.test(type) || device === "none" || !device.startsWith("/") && !device.includes(":")) continue;
    const existing = byDevice.get(device);
    if (existing) { existing.mounts.push(mount); continue; }
    const inode = inodeByMount.get(mount);
    byDevice.set(device, {
      device, type, totalBytes: Number(total), usedBytes: Number(used), availableBytes: Number(available), mounts: [mount],
      ...(inode && inode.total > 0 ? { inodesTotal: inode.total, inodesUsed: inode.used } : {}),
    });
  }
  // Root first, then the fullest.
  return [...byDevice.values()].sort((a, b) => (a.mounts.includes("/") ? -1 : b.mounts.includes("/") ? 1 : b.usedBytes / b.totalBytes - a.usedBytes / a.totalBytes));
}

export async function listFilesystems(): Promise<Filesystem[]> {
  const [space, inodes] = await Promise.all([
    run("df", ["-PT", "-B1"], { timeoutMs: 8_000 }),
    run("df", ["-Pi"], { timeoutMs: 8_000 }),
  ]);
  // df exits 1 when one mount can't be read (a stale network share) but still prints the rest.
  if (!space.stdout.trim()) throw new Error(space.stderr.trim() || "df gagal");
  return parseDf(space.stdout, inodes.stdout);
}

interface DockerDf {
  Images?: { Size: number; SharedSize?: number; Containers: number }[] | null;
  Containers?: { SizeRw?: number }[] | null;
  Volumes?: { UsageData?: { Size: number; RefCount: number } }[] | null;
  BuildCache?: { Size: number; InUse: boolean; Shared?: boolean }[] | null;
  LayersSize?: number;
}

export async function dockerDisk(): Promise<DockerDisk | undefined> {
  if (!(await dockerAvailable()).available) return undefined;
  const response = await dockerRequest("/system/df", { timeoutMs: 20_000 });
  if (!response.ok) return undefined;
  const df = (await response.json()) as DockerDf;
  const images = df.Images ?? [], containers = df.Containers ?? [], volumes = df.Volumes ?? [], cache = df.BuildCache ?? [];
  return {
    images: {
      count: images.length,
      bytes: df.LayersSize ?? images.reduce((sum, image) => sum + image.Size, 0),
      reclaimableBytes: images.filter((image) => image.Containers <= 0).reduce((sum, image) => sum + Math.max(0, image.Size - (image.SharedSize ?? 0)), 0),
    },
    containers: { count: containers.length, bytes: containers.reduce((sum, container) => sum + (container.SizeRw ?? 0), 0) },
    volumes: {
      count: volumes.length,
      bytes: volumes.reduce((sum, volume) => sum + Math.max(0, volume.UsageData?.Size ?? 0), 0),
      unusedCount: volumes.filter((volume) => volume.UsageData?.RefCount === 0).length,
    },
    buildCache: {
      count: cache.length,
      bytes: cache.filter((entry) => !entry.Shared).reduce((sum, entry) => sum + entry.Size, 0),
      reclaimableBytes: cache.filter((entry) => !entry.InUse && !entry.Shared).reduce((sum, entry) => sum + entry.Size, 0),
    },
  };
}

export interface FolderUsage { path: string; bytes: number }

/** `du -x -d1` output: "<bytes>\t<path>" per line, the folder itself last. */
export function parseDu(text: string, root: string): { total?: number; children: FolderUsage[] } {
  const rows = text.split("\n").map((line) => /^(\d+)\t(.+)$/.exec(line)).filter((match): match is RegExpExecArray => Boolean(match)).map((match) => ({ path: match[2]!, bytes: Number(match[1]) }));
  const total = rows.find((row) => row.path === root)?.bytes;
  return { total, children: rows.filter((row) => row.path !== root).sort((a, b) => b.bytes - a.bytes) };
}

/**
 * The largest folders directly under `path`, on one filesystem. Folders that
 * can't be read are skipped and counted, never fatal.
 */
export async function largestFolders(path: string, limit = 20) {
  if (!path.startsWith("/") || path.includes("\0") || path.split("/").includes("..") || path.length > 1024) throw new Error("Path harus absolut");
  const root = path.length > 1 ? path.replace(/\/+$/, "") : path;
  const result = await run("du", ["-x", "-d", "1", "-B1", "--", root], { timeoutMs: 45_000, maxBytes: 2 * 1024 * 1024 });
  if (result.timedOut) throw new Error("Pengukuran terlalu lama (lebih dari 45 detik). Pilih folder yang lebih kecil.");
  const parsed = parseDu(result.stdout, root);
  if (parsed.total === undefined && parsed.children.length === 0) throw new Error(result.stderr.trim().split("\n")[0] || "Folder tidak bisa dibaca");
  const skipped = result.stderr.split("\n").filter((line) => /Permission denied|Tidak diizinkan|cannot (read|access)/i.test(line)).length;
  return { path: root, totalBytes: parsed.total, folders: parsed.children.slice(0, limit), skipped };
}
