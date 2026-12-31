import { access, lstat, readFile, readdir } from "node:fs/promises";
import { constants } from "node:fs";
import { spawn } from "node:child_process";
import { homedir } from "node:os";
import { delimiter, join } from "node:path";

export interface BraveContainer {
  name: string;
  id: string;
}

interface BravePreferences {
  account_values?: {
    brave?: {
      containers?: {
        list?: unknown;
      };
    };
  };
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

async function preferencesFiles(configHome: string): Promise<string[]> {
  const softwareRoot = join(configHome, "BraveSoftware");
  let vendors;
  try {
    vendors = await readdir(softwareRoot, { withFileTypes: true });
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return [];
    throw error;
  }

  const files: string[] = [];
  for (const vendor of vendors) {
    if (!vendor.isDirectory()) continue;
    const vendorPath = join(softwareRoot, vendor.name);
    let profiles;
    try {
      profiles = await readdir(vendorPath, { withFileTypes: true });
    } catch {
      continue;
    }
    for (const profile of profiles) {
      if (!profile.isDirectory()) continue;
      const file = join(vendorPath, profile.name, "Preferences");
      try {
        const info = await lstat(file);
        if (info.isFile()) files.push(file);
      } catch {
        // A profile without Preferences is not initialized yet.
      }
    }
  }
  return files;
}

export async function listBraveContainers(configHome = process.env.XDG_CONFIG_HOME || join(homedir(), ".config")): Promise<BraveContainer[]> {
  const files = await preferencesFiles(configHome);
  const containers = new Map<string, BraveContainer>();
  for (const file of files) {
    let preferences: BravePreferences;
    try {
      preferences = JSON.parse(await readFile(file, "utf8")) as BravePreferences;
    } catch (error) {
      throw new Error(`Unable to read Brave Preferences at ${file}: ${error instanceof Error ? error.message : String(error)}`);
    }
    const list = preferences.account_values?.brave?.containers?.list;
    if (!Array.isArray(list)) continue;
    for (const item of list) {
      if (!isRecord(item) || typeof item.name !== "string" || !item.name.trim() || typeof item.id !== "string" || !item.id.trim()) continue;
      if (!containers.has(item.id)) containers.set(item.id, { name: item.name, id: item.id });
    }
  }
  return [...containers.values()].sort((a, b) => a.name.localeCompare(b.name));
}

export function findBraveContainer(name: string, containers: BraveContainer[]): BraveContainer {
  const matches = containers.filter((container) => container.name === name);
  if (matches.length === 0) throw new Error(`Brave container '${name}' was not found. Call brave_container_list to see available names.`);
  if (matches.length > 1) throw new Error(`Brave container name '${name}' is ambiguous across profiles; use a unique container name.`);
  return matches[0]!;
}

export function buildBraveLaunchArgs(container: string, url: string): string[] {
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    throw new Error("Invalid URL.");
  }
  if (!["http:", "https:", "about:"].includes(parsed.protocol)) {
    throw new Error("Only http, https, and about URLs can be opened in Brave.");
  }
  return [`--container=${container}`, parsed.href];
}

export async function findBraveBinary(pathValue = process.env.PATH ?? ""): Promise<string> {
  const names = ["brave-origin", "brave-browser", "brave", "brave-browser-stable"];
  for (const directory of pathValue.split(delimiter)) {
    if (!directory) continue;
    for (const name of names) {
      const candidate = join(directory, name);
      try {
        await access(candidate, constants.X_OK);
        return candidate;
      } catch {
        // Continue searching PATH.
      }
    }
  }
  throw new Error("Brave is not installed or its executable is not available in PATH. Install Brave first, then try again (checked brave-origin, brave-browser, brave, and brave-browser-stable).");
}

export async function openBraveContainerTab(container: string, url: string): Promise<{ binary: string; args: string[]; pid?: number }> {
  const binary = await findBraveBinary();
  const containers = await listBraveContainers();
  findBraveContainer(container, containers);
  const args = buildBraveLaunchArgs(container, url);

  return await new Promise((resolve, reject) => {
    let child: ReturnType<typeof spawn>;
    try {
      child = spawn(binary, args, { detached: true, stdio: "ignore" });
    } catch (error) {
      reject(error);
      return;
    }
    child.once("error", reject);
    child.once("spawn", () => {
      child.unref();
      resolve({ binary, args, ...(child.pid ? { pid: child.pid } : {}) });
    });
  });
}
