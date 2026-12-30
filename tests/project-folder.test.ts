import { expect, test } from "bun:test";
import { existsSync, mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { handleProjectsApi } from "../src/modules/dashboard/projects-api";

const post = async (body: object) => {
  const url = new URL("http://localhost/api/projects");
  return (await handleProjectsApi(new Request(url, { method: "POST", body: JSON.stringify(body) }), url))!;
};

test("creates the new project folder and refuses unsafe or taken names", async () => {
  const parent = mkdtempSync(join(tmpdir(), "new-project-"));
  expect((await post({ root: parent, name: "demo", create: true })).status).toBe(201);
  expect(existsSync(join(parent, "demo"))).toBe(true);
  expect((await post({ root: parent, name: "demo", create: true })).status).toBe(409);
  expect((await post({ root: parent, name: "../escape", create: true })).status).not.toBe(201);
});
