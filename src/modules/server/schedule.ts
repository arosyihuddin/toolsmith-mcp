/**
 * Scheduled jobs: systemd timers (system and user) and cron tables. Read-only.
 */
import { readdir, readFile, stat } from "node:fs/promises";
import { join } from "node:path";
import { envFor, scopeArgs, systemdTime, type SystemdScope } from "./systemd";
import { run, which } from "./util";

export interface TimerJob {
  kind: "timer";
  id: string;
  scope: SystemdScope;
  unit: string;
  description?: string;
  /** The unit it starts, e.g. logrotate.service. */
  activates?: string;
  /** OnCalendar expressions and monotonic rules (OnBootSec=10min, OnUnitActiveSec=1h). */
  schedule: string[];
  nextAt?: string;
  lastAt?: string;
  /** Result of the last run: success, or the failure reason. */
  result?: string;
  enabled?: boolean;
  active: boolean;
}

export interface CronJob {
  kind: "cron";
  id: string;
  /** File it came from, e.g. /etc/crontab, /etc/cron.d/certbot, or "crontab -l". */
  source: string;
  user?: string;
  schedule: string;
  command: string;
  nextAt?: string;
}

export interface CronFolder { path: string; period: string; scripts: string[] }

export interface ScheduleResult {
  timers: TimerJob[];
  cron: CronJob[];
  cronFolders: CronFolder[];
  warnings: string[];
}

/* --------------------------------- timers ---------------------------------- */

/** `systemctl show` blocks, keeping every value of a repeated key (TimersMonotonic appears once per rule). */
export function parseShowMulti(text: string): Record<string, string[]>[] {
  const blocks: Record<string, string[]>[] = [];
  let current: Record<string, string[]> = {};
  for (const line of text.split("\n")) {
    if (line.trim() === "") { if (Object.keys(current).length) blocks.push(current); current = {}; continue; }
    const index = line.indexOf("=");
    if (index <= 0) continue;
    (current[line.slice(0, index)] ??= []).push(line.slice(index + 1));
  }
  if (Object.keys(current).length) blocks.push(current);
  return blocks;
}

/** "{ OnCalendar=*-*-* 00:00:00 ; next_elapse=@1798477200 }" -> "OnCalendar=*-*-* 00:00:00" */
export function timerRule(value: string): string | undefined {
  const match = /^\{\s*([^;]+?)\s*;/.exec(value.trim());
  return match?.[1]?.replace(/USec=/, "Sec=");
}

interface ListedTimer { unit: string; next?: number; last?: number; activates?: string }

async function listTimersJson(scope: SystemdScope): Promise<Map<string, ListedTimer> | undefined> {
  const result = await run("systemctl", [...scopeArgs(scope), "list-timers", "--all", "--output=json", "--no-pager"], { timeoutMs: 5_000, env: envFor(scope) });
  if (result.code !== 0) return undefined;
  try {
    const list = JSON.parse(result.stdout) as ListedTimer[];
    return new Map(list.map((item) => [item.unit, item]));
  } catch { return undefined; }
}

const usecToIso = (value: number | undefined) => (value && value > 0 ? new Date(value / 1000).toISOString() : undefined);

export async function listTimers(scope: SystemdScope): Promise<TimerJob[]> {
  const listed = await run("systemctl", [...scopeArgs(scope), "list-units", "--type=timer", "--all", "--output=json", "--no-pager", "--plain"], { timeoutMs: 5_000, env: envFor(scope) });
  if (listed.code !== 0) {
    if (scope === "user" && /bus|XDG_RUNTIME_DIR/i.test(listed.stderr)) return [];
    throw new Error(listed.stderr.trim() || "systemctl list-units gagal");
  }
  let units: { unit: string; load: string; active: string; description?: string }[] = [];
  try { units = JSON.parse(listed.stdout); } catch { throw new Error("Output systemctl tidak bisa dibaca"); }
  units = units.filter((unit) => unit.load === "loaded");
  if (units.length === 0) return [];

  const props = ["Id", "Description", "Unit", "TimersCalendar", "TimersMonotonic", "NextElapseUSecRealtime", "LastTriggerUSec", "Result", "UnitFileState", "ActiveState"];
  const [shown, timing] = await Promise.all([
    run("systemctl", [...scopeArgs(scope), "show", "--no-pager", "--timestamp=unix", "-p", props.join(","), ...units.map((unit) => unit.unit)], { timeoutMs: 8_000, env: envFor(scope) }),
    listTimersJson(scope),
  ]);
  const blocks = new Map(parseShowMulti(shown.stdout).map((block) => [block.Id?.[0] ?? "", block]));
  return units.map((unit) => {
    const block = blocks.get(unit.unit) ?? {};
    const one = (key: string) => block[key]?.[0] || undefined;
    const listedTimer = timing?.get(unit.unit);
    const schedule = [...(block.TimersCalendar ?? []), ...(block.TimersMonotonic ?? [])].map(timerRule).filter((rule): rule is string => Boolean(rule));
    return {
      kind: "timer" as const,
      id: `timer:${scope}:${unit.unit}`,
      scope,
      unit: unit.unit,
      description: one("Description") ?? unit.description,
      activates: listedTimer?.activates ?? one("Unit"),
      schedule,
      nextAt: usecToIso(listedTimer?.next) ?? systemdTime(one("NextElapseUSecRealtime")),
      lastAt: usecToIso(listedTimer?.last) ?? systemdTime(one("LastTriggerUSec")),
      result: one("Result"),
      // "static" and "generated" timers are started by something else: neither on nor off.
      enabled: one("UnitFileState") === "enabled" ? true : one("UnitFileState") === "disabled" ? false : undefined,
      active: (one("ActiveState") ?? unit.active) === "active",
    };
  }).sort((a, b) => (a.nextAt ?? "9").localeCompare(b.nextAt ?? "9"));
}

/* ---------------------------------- cron ----------------------------------- */

const MACROS: Record<string, string> = {
  "@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *", "@weekly": "0 0 * * 0",
  "@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *",
};
const MONTHS = ["jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"];
const DAYS = ["sun", "mon", "tue", "wed", "thu", "fri", "sat"];

function parseField(field: string, min: number, max: number, names?: string[]): Set<number> | undefined {
  const out = new Set<number>();
  for (const part of field.toLowerCase().split(",")) {
    const [range, stepText] = part.split("/");
    const step = stepText === undefined ? 1 : Number(stepText);
    if (!Number.isInteger(step) || step < 1) return undefined;
    const value = (text: string) => {
      const named = names?.indexOf(text) ?? -1;
      return named >= 0 ? named + (min === 1 ? 1 : 0) : Number(text);
    };
    let lo = min, hi = max;
    if (range !== "*") {
      const [a, b] = range!.split("-");
      lo = value(a!);
      hi = b === undefined ? (stepText === undefined ? lo : max) : value(b);
    }
    if (!Number.isInteger(lo) || !Number.isInteger(hi) || lo < min || hi > max + (max === 6 ? 1 : 0) || lo > hi) return undefined;
    for (let n = lo; n <= hi; n += step) out.add(max === 6 && n === 7 ? 0 : n);
  }
  return out;
}

/** Next time a 5-field cron expression fires after `from` (local time), within ~a year. */
export function nextCronRun(expression: string, from = new Date()): Date | undefined {
  const expr = MACROS[expression.trim()] ?? expression.trim();
  const fields = expr.split(/\s+/);
  if (fields.length !== 5) return undefined;
  const minutes = parseField(fields[0]!, 0, 59);
  const hours = parseField(fields[1]!, 0, 23);
  const days = parseField(fields[2]!, 1, 31);
  const months = parseField(fields[3]!, 1, 12, MONTHS);
  const weekdays = parseField(fields[4]!, 0, 6, DAYS);
  if (!minutes || !hours || !days || !months || !weekdays) return undefined;
  const anyDay = fields[2] === "*", anyWeekday = fields[4] === "*";
  const t = new Date(from.getTime());
  t.setSeconds(0, 0);
  t.setMinutes(t.getMinutes() + 1);
  for (let guard = 0; guard < 400 * 24 * 60; ) {
    if (!months.has(t.getMonth() + 1)) { t.setMonth(t.getMonth() + 1, 1); t.setHours(0, 0); guard += 1440; continue; }
    // Cron's rule: when both day fields are restricted, either one matching is enough.
    const dayOk = anyDay && anyWeekday ? true : anyDay ? weekdays.has(t.getDay()) : anyWeekday ? days.has(t.getDate()) : days.has(t.getDate()) || weekdays.has(t.getDay());
    if (!dayOk) { t.setDate(t.getDate() + 1); t.setHours(0, 0); guard += 1440; continue; }
    if (!hours.has(t.getHours())) { t.setHours(t.getHours() + 1, 0); guard += 60; continue; }
    if (!minutes.has(t.getMinutes())) { t.setMinutes(t.getMinutes() + 1); guard += 1; continue; }
    return t;
  }
  return undefined;
}

/** Lines of a crontab. System tables (/etc/crontab, /etc/cron.d) have a user column. */
export function parseCrontab(text: string, source: string, systemTable: boolean, now = new Date()): CronJob[] {
  const jobs: CronJob[] = [];
  text.split("\n").forEach((raw, index) => {
    const line = raw.trim();
    if (!line || line.startsWith("#") || /^[A-Za-z_][A-Za-z0-9_]*\s*=/.test(line)) return;
    let schedule: string, rest: string[];
    const parts = line.split(/\s+/);
    if (parts[0]!.startsWith("@")) {
      if (parts[0] === "@reboot") { schedule = "@reboot"; rest = parts.slice(1); }
      else if (MACROS[parts[0]!]) { schedule = parts[0]!; rest = parts.slice(1); }
      else return;
    } else {
      if (parts.length < 6) return;
      schedule = parts.slice(0, 5).join(" ");
      rest = parts.slice(5);
    }
    const user = systemTable ? rest.shift() : undefined;
    const command = rest.join(" ");
    if (!command) return;
    const next = schedule === "@reboot" ? undefined : nextCronRun(schedule, now);
    jobs.push({ kind: "cron", id: `cron:${source}:${index + 1}`, source, ...(user ? { user } : {}), schedule, command, ...(next ? { nextAt: next.toISOString() } : {}) });
  });
  return jobs;
}

async function readIfAllowed(path: string): Promise<string | undefined | null> {
  try { return await readFile(path, "utf8"); }
  catch (error) { return (error as NodeJS.ErrnoException).code === "ENOENT" ? undefined : null; }
}

export async function listCron(): Promise<{ jobs: CronJob[]; folders: CronFolder[]; warnings: string[] }> {
  const jobs: CronJob[] = [];
  const warnings: string[] = [];
  const main = await readIfAllowed("/etc/crontab");
  if (main) jobs.push(...parseCrontab(main, "/etc/crontab", true));
  let entries: string[] = [];
  try { entries = await readdir("/etc/cron.d"); } catch {}
  for (const name of entries.filter((entry) => !entry.startsWith(".") && !entry.endsWith("~")).sort()) {
    const text = await readIfAllowed(join("/etc/cron.d", name));
    if (text) jobs.push(...parseCrontab(text, join("/etc/cron.d", name), true));
    else if (text === null) warnings.push(`Tidak ada izin baca: /etc/cron.d/${name}`);
  }
  // The current user's own table; other users' tables need root.
  if (which("crontab")) {
    const own = await run("crontab", ["-l"], { timeoutMs: 3_000 });
    if (own.code === 0) jobs.push(...parseCrontab(own.stdout, "crontab -l", false));
  }
  const folders: CronFolder[] = [];
  for (const period of ["hourly", "daily", "weekly", "monthly"]) {
    const path = `/etc/cron.${period}`;
    try {
      const names = (await readdir(path)).filter((name) => !name.startsWith(".") && name !== "0anacron");
      const scripts: string[] = [];
      for (const name of names) { try { if ((await stat(join(path, name))).isFile()) scripts.push(name); } catch {} }
      if (scripts.length) folders.push({ path, period, scripts: scripts.sort() });
    } catch {}
  }
  return { jobs, folders, warnings };
}

export async function getSchedule(): Promise<ScheduleResult> {
  const warnings: string[] = [];
  const settle = async <T>(label: string, load: () => Promise<T>, fallback: T): Promise<T> => {
    try { return await load(); } catch (error) { warnings.push(`${label}: ${error instanceof Error ? error.message : String(error)}`); return fallback; }
  };
  const hasSystemd = Boolean(which("systemctl"));
  const [system, user, cron] = await Promise.all([
    hasSystemd ? settle("Timer sistem", () => listTimers("system"), []) : Promise.resolve([]),
    hasSystemd ? settle("Timer user", () => listTimers("user"), []) : Promise.resolve([]),
    settle("Cron", listCron, { jobs: [], folders: [], warnings: [] }),
  ]);
  return { timers: [...system, ...user], cron: cron.jobs, cronFolders: cron.folders, warnings: [...warnings, ...cron.warnings] };
}
