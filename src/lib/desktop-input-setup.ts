import { accessSync, closeSync, constants, existsSync, openSync } from "node:fs";
import { chmod, copyFile, mkdir, mkdtemp, readFile, rename, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { spawnSync } from "node:child_process";

/**
 * One-time setup of the bundled ydotool: binaries in ~/.toolsmith/bin, a udev
 * rule for /dev/uinput (the only step needing sudo) and a ydotoold user service.
 * Best effort: a failure here never fails the Toolsmith install.
 */
export const YDOTOOL_UNIT = "toolsmith-ydotoold.service";
const DEFAULT_DESKTOP_INPUT_ENABLED = false;
export const UDEV_RULE_FILE = "/etc/udev/rules.d/60-toolsmith-uinput.rules";
/** Without the module loaded at boot, udev has no device to give the user access to. */
export const MODULES_FILE = "/etc/modules-load.d/toolsmith-uinput.conf";
export const UDEV_RULE = 'KERNEL=="uinput", SUBSYSTEM=="misc", TAG+="uaccess", OPTIONS+="static_node=uinput"\n';

export interface SetupOptions {
  appDir: string;
  binDir: string;
  unitDir: string;
  log: (message: string) => void;
  /** Allow sudo for the udev rule; false only refreshes binaries and the service. */
  allowSudo: boolean;
  arch?: string;
  /** Run a command; true on exit code 0. */
  run?: (argv: string[]) => boolean;
  uinputWritable?: () => boolean;
  udevRuleExists?: () => boolean;
}

const run = (argv: string[]) => spawnSync(argv[0]!, argv.slice(1), { stdio: "inherit" }).status === 0;

function canWriteUinput(): boolean {
  try { accessSync("/dev/uinput", constants.W_OK); return true; } catch { return false; }
}

export function ydotooldUnit(binDir: string): string {
  return `[Unit]\nDescription=ydotool daemon for Toolsmith\n\n[Service]\nExecStart="${join(binDir, "ydotoold")}"\nRestart=on-failure\nRestartSec=5\n\n[Install]\nWantedBy=default.target\n`;
}

export async function setupDesktopInput(options: SetupOptions): Promise<"ready" | "needs-permission" | "not-bundled"> {
  const exec = options.run ?? run;
  const writable = options.uinputWritable ?? canWriteUinput;
  const arch = options.arch ?? (process.arch === "arm64" ? "aarch64" : "x86_64");
  const source = join(options.appDir, "vendor", "ydotool", arch);
  if (!existsSync(join(source, "ydotool")) || !existsSync(join(source, "ydotoold"))) return "not-bundled";

  await mkdir(options.binDir, { recursive: true });
  for (const name of ["ydotool", "ydotoold"]) {
    // Replace atomically: the old daemon may still be running.
    const temporary = join(options.binDir, `${name}.tmp-${process.pid}`);
    await copyFile(join(source, name), temporary);
    await chmod(temporary, 0o755);
    await rename(temporary, join(options.binDir, name));
  }

  let ruleInstalled = (options.udevRuleExists ?? (() => existsSync(UDEV_RULE_FILE)))();
  if (!writable() && options.allowSudo) {
    options.log(`Desktop input needs access to /dev/uinput. Adding ${UDEV_RULE_FILE} (asks for sudo once).`);
    options.log("The logged-in desktop user will be able to send keyboard and mouse input.");
    const scratch = await mkdtemp(join(tmpdir(), "toolsmith-udev-"));
    try {
      const rule = join(scratch, "rule");
      await writeFile(rule, UDEV_RULE, { mode: 0o644 });
      if (exec(["sudo", "install", "-m", "644", rule, UDEV_RULE_FILE])) {
        ruleInstalled = true;
        const modules = join(scratch, "modules");
        await writeFile(modules, "uinput\n", { mode: 0o644 });
        exec(["sudo", "install", "-m", "644", modules, MODULES_FILE]);
        exec(["sudo", "modprobe", "uinput"]);
        exec(["sudo", "udevadm", "control", "--reload-rules"]);
        exec(["sudo", "udevadm", "trigger", "--sysname-match=uinput", "--settle"]);
      }
    } finally {
      await rm(scratch, { recursive: true, force: true });
    }
  }

  // A distribution ydotool.service owns the same socket; a second daemon would only crash-loop.
  if (exec(["systemctl", "--user", "is-active", "--quiet", "ydotool.service"])) return "ready";

  await mkdir(options.unitDir, { recursive: true });
  await writeFile(join(options.unitDir, YDOTOOL_UNIT), ydotooldUnit(options.binDir));
  exec(["systemctl", "--user", "daemon-reload"]);
  // Enabling without any access would only restart a failing daemon at every login.
  if (writable() || ruleInstalled) exec(["systemctl", "--user", "enable", YDOTOOL_UNIT]);
  if (!writable()) {
    options.log("/dev/uinput is not writable yet. Run `toolsmith setup-input`, or log out and in again.");
    return "needs-permission";
  }
  exec(["systemctl", "--user", "restart", YDOTOOL_UNIT]);
  return "ready";
}

/**
 * Ask on the controlling terminal: stdin is the script itself under `curl | bash`.
 * Returns undefined without a terminal, null when input ends without an answer.
 */
export function askTerminal(question: string): string | null | undefined {
  try { closeSync(openSync("/dev/tty", "r+")); } catch { return undefined; }
  const answer = spawnSync(
    "sh",
    ["-c", 'printf "%s" "$1" >/dev/tty; IFS= read -r reply </dev/tty && printf "%s" "$reply"', "sh", question],
    { stdio: ["inherit", "pipe", "inherit"], encoding: "utf8" },
  );
  return answer.status === 0 ? answer.stdout : null;
}

/**
 * Whether to enable desktop input. Without a terminal nobody can consent to
 * sudo, so only an earlier "yes" is kept.
 */
export function chooseDesktopInput(options: {
  previous: boolean | undefined;
  ask?: (question: string) => string | null | undefined;
}): boolean | undefined {
  // Opt-in everywhere: only an earlier "yes" makes Enter mean yes.
  const fallback = options.previous ?? DEFAULT_DESKTOP_INPUT_ENABLED;
  const question = `[toolsmith] Enable desktop keyboard and mouse input (ydotool, asks for sudo)? ${fallback ? "[Y/n]" : "[y/N]"} `;
  const ask = options.ask ?? askTerminal;
  for (let attempt = 0; attempt < 3; attempt++) {
    const answer = ask(question);
    if (answer === undefined) return options.previous;
    if (answer === null) return false;
    const reply = answer.trim().toLowerCase();
    if (!reply) return fallback;
    if (reply === "y" || reply === "yes") return true;
    if (reply === "n" || reply === "no") return false;
  }
  return false;
}

/** The user's saved choice; undefined when never asked. */
export async function readDesktopInputChoice(file: string): Promise<boolean | undefined> {
  try {
    const saved = JSON.parse(await readFile(file, "utf8")) as { enabled?: unknown };
    return typeof saved.enabled === "boolean" ? saved.enabled : undefined;
  } catch { return undefined; }
}

export async function writeDesktopInputChoice(file: string, enabled: boolean) {
  await writeFile(file, JSON.stringify({ enabled }) + "\n", { mode: 0o600 });
}

export function hasBundledYdotool(appDir: string, arch = process.arch === "arm64" ? "aarch64" : "x86_64") {
  return ["ydotool", "ydotoold"].every((name) => existsSync(join(appDir, "vendor", "ydotool", arch, name)));
}

/**
 * install asks, update follows the saved choice without sudo, and
 * `setup-input` (setup) is itself the yes.
 */
export async function applyDesktopInput(
  mode: "install" | "update" | "setup",
  options: Omit<SetupOptions, "allowSudo"> & {
    choiceFile: string;
    env?: Record<string, string | undefined>;
    ask?: (question: string) => string | null | undefined;
  },
) {
  const env = options.env ?? process.env;
  // The skip variable is for unattended installs; an explicit setup-input still runs.
  if (mode !== "setup" && env.TOOLSMITH_SKIP_DESKTOP_INPUT === "1") return;
  if (!hasBundledYdotool(options.appDir, options.arch)) {
    options.log("This build does not bundle ydotool. See docs/desktop-input.md for manual setup.");
    return;
  }
  const previous = await readDesktopInputChoice(options.choiceFile);
  let enabled: boolean | undefined = true;
  if (mode === "install") {
    enabled = chooseDesktopInput({ previous, ask: options.ask });
  } else if (mode === "update") enabled = previous;
  if (enabled !== true) {
    if (enabled === false && mode === "install") {
      await writeDesktopInputChoice(options.choiceFile, false);
      await removeDesktopInput(options);
    }
    options.log("Desktop input is not enabled. Turn it on later with: toolsmith setup-input");
    return;
  }
  await writeDesktopInputChoice(options.choiceFile, true);
  const state = await setupDesktopInput({ ...options, allowSudo: mode !== "update" });
  if (state === "ready") options.log("Desktop keyboard and mouse input is set up.");
}

export async function removeDesktopInput(options: Pick<SetupOptions, "binDir" | "unitDir" | "log" | "run">) {
  const unit = join(options.unitDir, YDOTOOL_UNIT);
  if (!existsSync(unit)) return;
  const exec = options.run ?? run;
  exec(["systemctl", "--user", "disable", "--now", YDOTOOL_UNIT]);
  await rm(unit, { force: true });
  for (const name of ["ydotool", "ydotoold"]) await rm(join(options.binDir, name), { force: true });
  if (existsSync(UDEV_RULE_FILE)) options.log(`To remove the input permission too: sudo rm ${UDEV_RULE_FILE} ${MODULES_FILE}`);
}
