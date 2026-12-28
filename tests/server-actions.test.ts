import { beforeEach, describe, expect, test } from "bun:test";
import { availableActions, blockedReason, builtInProtections, getActionHistory, getActionSettings, isCritical, runServiceAction, saveActionSettings } from "../src/modules/server/actions";
import type { ServiceInfo } from "../src/modules/server/types";

const svc = (patch: Partial<ServiceInfo>): ServiceInfo => ({ id: "docker:0123456789ab", source: "docker", name: "web", status: "running", state: "Up", ports: [], hasLogs: true, ...patch });

describe("server action settings", () => {
  beforeEach(() => { saveActionSettings({ enabled: false, protected: [] }); });

  test("are off by default and validated", () => {
    expect(getActionSettings().enabled).toBe(false);
    expect(() => saveActionSettings({ enabled: "yes" })).toThrow();
    expect(saveActionSettings({ protected: [" api ", "api", ""] }).protected).toEqual(["api"]);
  });

  test("every action is disabled while the switch is off", () => {
    const actions = availableActions(svc({}));
    expect(actions.map((a) => a.action)).toEqual(["restart", "stop"]);
    expect(actions.every((a) => a.disabledReason)).toBe(true);
  });

  test("refuses to run while disabled, and records nothing", async () => {
    const before = getActionHistory().length;
    await expect(runServiceAction(svc({}), { action: "restart", actor: "test" })).rejects.toMatchObject({ code: "ACTIONS_DISABLED" });
    expect(getActionHistory().length).toBe(before);
  });
});

describe("protections", () => {
  beforeEach(() => { saveActionSettings({ enabled: true, protected: [] }); });

  test("core units and Toolsmith itself get no actions", () => {
    for (const unit of ["toolsmith.service", "dbus.service", "systemd-journald.service", "ssh.service", "NetworkManager.service", "user@1000.service"]) {
      const service = svc({ id: `systemd:system:${unit}`, source: "systemd", name: unit.replace(/\.service$/, "") });
      expect(blockedReason(service)).toBeTruthy();
      expect(availableActions(service)).toEqual([]);
    }
  });

  test("the built-in lists shown in settings match the rules that apply", () => {
    const sample = (name: string) => name.replace("<uid>", "1000").replace("*", "journald");
    const { protected: shielded, blocked } = builtInProtections();
    for (const { name, match } of shielded) {
      const unit = match === "contains" ? `${name}ql-16.service` : `${name}.service`;
      expect(isCritical(svc({ id: `systemd:system:${unit}`, source: "systemd", name: unit.replace(/\.service$/, "") }), getActionSettings())).toBe(true);
    }
    for (const { name } of blocked) {
      const unit = `${sample(name)}${sample(name).endsWith(".service") ? "" : ".service"}`;
      expect(blockedReason(svc({ id: `systemd:user:${unit}`, source: "systemd", name: sample(name) }))).toBeTruthy();
    }
  });

  test("critical and user-protected services need the name typed back", async () => {
    expect(isCritical(svc({ name: "postgres-main" }), getActionSettings())).toBe(true);
    const plain = svc({ name: "api" });
    expect(availableActions(plain).find((a) => a.action === "stop")?.confirm).toBe("simple");
    saveActionSettings({ protected: ["api"] });
    expect(availableActions(plain).find((a) => a.action === "stop")?.confirm).toBe("typed");
    await expect(runServiceAction(plain, { action: "stop", confirm: "ap", actor: "test" })).rejects.toMatchObject({ code: "CONFIRM_MISMATCH" });
  });

  test("only actions that fit the state are offered", async () => {
    expect(availableActions(svc({ status: "exited" })).map((a) => a.action)).toEqual(["start"]);
    expect(availableActions(svc({ group: "shop" })).map((a) => a.action)).toContain("compose-restart");
    expect(availableActions(svc({ id: "nginx:site:a@80", source: "nginx" }))).toEqual([]);
    await expect(runServiceAction(svc({ status: "exited" }), { action: "stop", actor: "test" })).rejects.toMatchObject({ code: "ACTION_UNAVAILABLE" });
  });

  test("system units need the sudo password", () => {
    const unit = svc({ id: "systemd:system:myapp.service", source: "systemd", name: "myapp" });
    const actions = availableActions(unit);
    expect(actions.every((a) => a.sudo)).toBe(true);
    expect(actions.every((a) => a.disabledReason?.includes("sudo"))).toBe(true);
  });
});
