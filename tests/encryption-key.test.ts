import { afterEach, describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { encryptionKeyBytes, encryptionKeyValue, isEncryptionKeyConfigured } from "../src/lib/encryption-key";

const saved = { next: process.env.TOOLSMITH_ENCRYPTION_KEY, old: process.env.TOOLSMITH_SUDO_ENCRYPTION_KEY };
afterEach(() => {
  for (const [key, value] of [["TOOLSMITH_ENCRYPTION_KEY", saved.next], ["TOOLSMITH_SUDO_ENCRYPTION_KEY", saved.old]] as const) {
    if (value === undefined) delete process.env[key]; else process.env[key] = value;
  }
});

describe("encryption key naming", () => {
  test("new env name is used", () => {
    delete process.env.TOOLSMITH_SUDO_ENCRYPTION_KEY;
    process.env.TOOLSMITH_ENCRYPTION_KEY = "n".repeat(40);
    expect(encryptionKeyValue()).toBe("n".repeat(40));
    expect(isEncryptionKeyConfigured()).toBe(true);
  });

  test("old env name still works", () => {
    delete process.env.TOOLSMITH_ENCRYPTION_KEY;
    process.env.TOOLSMITH_SUDO_ENCRYPTION_KEY = "o".repeat(40);
    expect(isEncryptionKeyConfigured()).toBe(true);
    expect(encryptionKeyBytes("test").length).toBe(32);
  });

  test("short key is rejected with the new name in the message", () => {
    delete process.env.TOOLSMITH_SUDO_ENCRYPTION_KEY;
    process.env.TOOLSMITH_ENCRYPTION_KEY = "replace-with-a-stable-secret";
    expect(isEncryptionKeyConfigured()).toBe(false);
    expect(() => encryptionKeyBytes("menyimpan akun browser")).toThrow(/security\.encryption_key/);
  });

  test("config file: encryption_key and legacy sudo_encryption_key are both read", async () => {
    const dir = mkdtempSync(join(tmpdir(), "ts-key-"));
    const run = async (security: string) => {
      const file = join(dir, "config.yml");
      writeFileSync(file, "security:\n" + security + "\n");
      const proc = Bun.spawn(["bun", "-e", "await import('./src/lib/config.ts'); const m = await import('./src/lib/encryption-key.ts'); console.log(m.encryptionKeyValue() ?? '')"], {
        cwd: join(import.meta.dir, ".."),
        env: { PATH: process.env.PATH, HOME: process.env.HOME, NODE_ENV: "test", TOOLSMITH_CONFIG: file, TOOLSMITH_DATA_DIR: dir },
        stdout: "pipe", stderr: "pipe",
      });
      const out = (await new Response(proc.stdout).text()).trim();
      await proc.exited;
      return out.split("\n").pop();
    };
    expect(await run("  encryption_key: " + "a".repeat(40))).toBe("a".repeat(40));
    expect(await run("  sudo_encryption_key: " + "b".repeat(40))).toBe("b".repeat(40));
    expect(await run("  encryption_key: " + "a".repeat(40) + "\n  sudo_encryption_key: " + "b".repeat(40))).toBe("a".repeat(40));
    void readFileSync;
  });
});
