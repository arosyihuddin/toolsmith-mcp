import { describe, expect, test } from "bun:test";
import { nextCronRun, parseCrontab, parseShowMulti, timerRule } from "../src/modules/server/schedule";
import { parseDf, parseDu } from "../src/modules/server/disk";
import { parseUfw } from "../src/modules/server/security";

describe("cron", () => {
  const at = (iso: string) => new Date(iso);
  test("next run of common expressions", () => {
    expect(nextCronRun("*/15 * * * *", at("2026-12-28T10:07:30"))!.getMinutes()).toBe(15);
    const daily = nextCronRun("30 2 * * *", at("2026-12-28T10:00:00"))!;
    expect([daily.getDate(), daily.getHours(), daily.getMinutes()]).toEqual([29, 2, 30]);
    const monday = nextCronRun("0 9 * * mon", at("2026-12-28T10:00:00"))!; // 28 Dec 2026 is a Monday
    expect([monday.getDay(), monday.getDate()]).toEqual([1, 4]);
    expect(nextCronRun("@monthly", at("2026-12-28T10:00:00"))!.getMonth()).toBe(0);
    expect(nextCronRun("0 0 31 2 *")).toBeUndefined();
    expect(nextCronRun("not a cron")).toBeUndefined();
  });

  test("either day field matches when both are restricted", () => {
    // The 1st of the month or any Friday.
    const next = nextCronRun("0 0 1 * 5", at("2026-12-28T10:00:00"))!;
    expect([next.getMonth(), next.getDate()]).toEqual([0, 1]);
  });

  test("system tables have a user column; variables and comments are skipped", () => {
    const jobs = parseCrontab("SHELL=/bin/sh\n# comment\n17 * * * * root cd / && run-parts --report /etc/cron.hourly\n@reboot root /usr/bin/boot-task\n", "/etc/crontab", true);
    expect(jobs.map((job) => [job.schedule, job.user, job.command])).toEqual([
      ["17 * * * *", "root", "cd / && run-parts --report /etc/cron.hourly"],
      ["@reboot", "root", "/usr/bin/boot-task"],
    ]);
    expect(jobs[0]!.nextAt).toBeTruthy();
    expect(jobs[1]!.nextAt).toBeUndefined();
    expect(parseCrontab("0 3 * * * /home/me/backup.sh", "crontab -l", false)[0]!.user).toBeUndefined();
  });
});

describe("systemd timers", () => {
  test("repeated keys are kept and rules are readable", () => {
    const blocks = parseShowMulti("Id=a.timer\nTimersMonotonic={ OnUnitActiveUSec=1h ; next_elapse=6h }\nTimersMonotonic={ OnBootUSec=10min ; next_elapse=10min }\n\nId=b.timer\n");
    expect(blocks[0]!.TimersMonotonic!.map((value) => timerRule(value))).toEqual(["OnUnitActiveSec=1h", "OnBootSec=10min"]);
    expect(timerRule("{ OnCalendar=*-*-* 00:00:00 ; next_elapse=@1798477200 }")).toBe("OnCalendar=*-*-* 00:00:00");
    expect(blocks[1]!.Id).toEqual(["b.timer"]);
  });
});

describe("disk", () => {
  test("df keeps real filesystems, one entry per device", () => {
    const df = [
      "Filesystem Type 1-blocks Used Available Capacity Mounted on",
      "/dev/nvme0n1p2 btrfs 1000 400 600 40% /",
      "tmpfs tmpfs 100 1 99 1% /run",
      "/dev/nvme0n1p2 btrfs 1000 400 600 40% /home",
      "/dev/sdb1 ext4 500 450 50 90% /mnt/data disk",
      "figcraft.AppImage fuse.figcraft 80 80 0 100% /tmp/.mount_x",
    ].join("\n");
    const result = parseDf(df);
    expect(result.map((fs) => [fs.device, fs.mounts])).toEqual([["/dev/nvme0n1p2", ["/", "/home"]], ["/dev/sdb1", ["/mnt/data disk"]]]);
  });

  test("du lists children largest first", () => {
    expect(parseDu("10\t/srv/a\n30\t/srv/b\n45\t/srv\n", "/srv")).toEqual({ total: 45, children: [{ path: "/srv/b", bytes: 30 }, { path: "/srv/a", bytes: 10 }] });
  });
});

describe("ufw", () => {
  test("status verbose", () => {
    const text = `Status: active
Logging: on (low)
Default: deny (incoming), allow (outgoing), disabled (routed)
New profiles: skip

To                         Action      From
--                         ------      ----
22/tcp                     ALLOW IN    Anywhere                   # ssh
80,443/tcp                 ALLOW IN    10.0.0.0/8
22/tcp (v6)                ALLOW IN    Anywhere (v6)              # ssh
`;
    const result = parseUfw(text);
    expect(result.active).toBe(true);
    expect(result.defaults).toBe("deny (incoming), allow (outgoing), disabled (routed)");
    expect(result.rules).toEqual([
      { to: "22/tcp", action: "ALLOW IN", from: "Anywhere", comment: "ssh", v6: false },
      { to: "80,443/tcp", action: "ALLOW IN", from: "10.0.0.0/8", v6: false },
      { to: "22/tcp (v6)", action: "ALLOW IN", from: "Anywhere (v6)", comment: "ssh", v6: true },
    ]);
    expect(parseUfw("Status: inactive\n").active).toBe(false);
  });
});

describe("certificates", () => {
  const openssl = Bun.which("openssl");
  test.skipIf(!openssl)("reads names, issuer and days left", async () => {
    const { describeCertificate } = await import("../src/modules/server/security");
    const dir = `${process.env.TMPDIR ?? "/tmp"}/ts-cert-${process.pid}`;
    Bun.spawnSync(["mkdir", "-p", dir]);
    const result = Bun.spawnSync([openssl!, "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", `${dir}/k.pem`, "-out", `${dir}/c.pem`, "-days", "30", "-subj", "/O=Test CA/CN=example.test", "-addext", "subjectAltName=DNS:example.test,DNS:www.example.test"], { stderr: "ignore" });
    expect(result.exitCode).toBe(0);
    const info = describeCertificate(await Bun.file(`${dir}/c.pem`).text());
    Bun.spawnSync(["rm", "-rf", dir]);
    expect(info.subject).toBe("example.test");
    expect(info.names).toEqual(["example.test", "www.example.test"]);
    expect(info.issuer).toBe("Test CA");
    expect(info.daysLeft).toBeGreaterThanOrEqual(29);
  });
});
