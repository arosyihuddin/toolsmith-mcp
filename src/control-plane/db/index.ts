import { repairProjectSearch } from "./repair";
import { mkdirSync } from "node:fs";
import { resolve } from "node:path";
import { Database } from "bun:sqlite";
import { drizzle } from "drizzle-orm/bun-sqlite";
import { migrate } from "drizzle-orm/bun-sqlite/migrator";
import * as schema from "./schema";
import { config } from "../../lib/config";

const dataDir = resolve(
  process.env.TOOLSMITH_DATA_DIR ??
    (config.nodeEnv === "development"
      ? "./data"
      : config.nodeEnv === "test"
        ? "./.test-data"
        : "/var/lib/toolsmith"),
);

mkdirSync(dataDir, { recursive: true });

export const dataDirectory = dataDir;
export const sqlite = new Database(resolve(dataDir, "control-plane.db"));
sqlite.exec("PRAGMA journal_mode = WAL; PRAGMA foreign_keys = ON;");

export const db = drizzle({ client: sqlite, schema });

const migrationsFolder = resolve(import.meta.dir, "migrations");
migrate(db, { migrationsFolder });
if (repairProjectSearch(sqlite, migrationsFolder)) console.warn("[toolsmith] project search schema repaired (migration 0007 draft)");
