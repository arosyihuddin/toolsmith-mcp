import { lstat } from "node:fs/promises";
import { resolve } from "node:path";
import { workspacePath } from "./workspace-api";
import { assertSafePathWithinRoot, atomicWriteFileWithinRoot, readDirectoryWithinRoot, readRegularFileWithinRoot, streamRegularFileWithinRoot } from "../../lib/secure-filesystem";

async function getGitIgnoredNames(target: string, names: string[]) {
  if (!names.length) return new Set<string>();
  try {
    const proc = Bun.spawn(
      ["git", "-C", target, "check-ignore", "--no-index", "--stdin"],
      {
        stdin: new Blob([names.join("\n") + "\n"]),
        stdout: "pipe",
        stderr: "ignore",
      },
    );
    const output = await new Response(proc.stdout).text();
    await proc.exited;
    return new Set(output.split("\n").filter(Boolean));
  } catch {
    return new Set<string>();
  }
}

async function getWorkspaceEntries(input: string | null) {
  const { target, relativePath, root } = workspacePath(input);
  await assertSafePathWithinRoot(target, root);
  const entries = await readDirectoryWithinRoot(target, root);
  const ignoredNames = await getGitIgnoredNames(
    target,
    entries.map((entry) => entry.name),
  );
  const items = (
    await Promise.all(
      entries.map(async (entry) => {
        const fullPath = resolve(target, entry.name);
        try {
          await assertSafePathWithinRoot(fullPath, root);
          const info = await lstat(fullPath);
          if (info.isSymbolicLink()) return null;
          return {
            name: entry.name,
            type: entry.isDirectory() ? "directory" : "file",
            size: entry.isFile() ? info.size : null,
            modified: info.mtime.toISOString(),
            ignored: ignoredNames.has(entry.name),
          };
        } catch {
          return null;
        }
      }),
    )
  ).filter((item): item is NonNullable<typeof item> => item !== null);
  items.sort((a, b) =>
    a.type === b.type
      ? a.name.localeCompare(b.name)
      : a.type === "directory"
        ? -1
        : 1,
  );
  return { path: relativePath, items };
}

export async function handleWorkspaceFilesApi(request: Request, url: URL): Promise<Response | null> {
  if (url.pathname === "/api/workspace") {
    try {
      return Response.json(
        await getWorkspaceEntries(url.searchParams.get("path")),
        { headers: { "cache-control": "no-store" } },
      );
    } catch (error) {
      return Response.json(
        {
          error:
            error instanceof Error ? error.message : "Unable to read workspace",
        },
        { status: 400 },
      );
    }
  }
  if (url.pathname === "/api/workspace/file" && request.method === "PUT") {
    try {
      const requested = url.searchParams.get("path");
      if (!requested) throw new Error("File path is required");
      const { target, root } = workspacePath(requested);
      await assertSafePathWithinRoot(target, root);
      const info = await lstat(target);
      if (!info.isFile()) throw new Error("Workspace entry is not a file");
      if (info.size > 512 * 1024)
        throw new Error("File is too large to edit (limit 512 KiB)");
      const contentType = request.headers.get("content-type") ?? "";
      if (!contentType.startsWith("text/"))
        throw new Error("Only text files can be edited");
      const content = await request.text();
      if (Buffer.byteLength(content, "utf8") > 512 * 1024)
        throw new Error("File content is too large (limit 512 KiB)");
      await atomicWriteFileWithinRoot(target, root, content);
      const updated = await lstat(target);
      return Response.json(
        {
          path: requested,
          size: updated.size,
          modified: updated.mtime.toISOString(),
          saved: true,
        },
        { headers: { "cache-control": "no-store" } },
      );
    } catch (error) {
      return Response.json(
        {
          error: error instanceof Error ? error.message : "Unable to save file",
        },
        { status: 400 },
      );
    }
  }
  if (url.pathname === "/api/workspace/preview") {
    try {
      const requested = url.searchParams.get("path");
      if (!requested) throw new Error("File path is required");
      const { target, root } = workspacePath(requested);
      await assertSafePathWithinRoot(target, root);
      const info = await lstat(target);
      if (!info.isFile()) throw new Error("Workspace entry is not a file");
      const content = await streamRegularFileWithinRoot(target, root);
      const contentType = Bun.file(target).type || "application/octet-stream";
      return new Response(content, {
        headers: {
          "cache-control": "private, max-age=60",
          "content-type": contentType,
          "content-length": String(info.size),
          "content-disposition": "inline",
        },
      });
    } catch (error) {
      return Response.json(
        {
          error:
            error instanceof Error ? error.message : "Unable to preview file",
        },
        { status: 400 },
      );
    }
  }
  if (url.pathname === "/api/workspace/file") {
    try {
      const requested = url.searchParams.get("path");
      if (!requested) throw new Error("File path is required");
      const { target, root } = workspacePath(requested);
      await assertSafePathWithinRoot(target, root);
      const info = await lstat(target);
      if (!info.isFile()) throw new Error("Workspace entry is not a file");
      if (info.size > 512 * 1024)
        throw new Error("File is too large to preview (limit 512 KiB)");
      return Response.json(
        {
          path: requested,
          content: (await readRegularFileWithinRoot(target, root)).toString("utf8"),
          size: info.size,
          modified: info.mtime.toISOString(),
        },
        { headers: { "cache-control": "no-store" } },
      );
    } catch (error) {
      return Response.json(
        {
          error: error instanceof Error ? error.message : "Unable to read file",
        },
        { status: 400 },
      );
    }
  }
  return null;
}
