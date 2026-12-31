package servermode

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSystemdTimerDiscovery(t *testing.T) {
	dir := t.TempDir()
	fakeCommand(t, dir, "systemctl", `case "$1" in
list-units) echo '[{"unit":"backup.timer","load":"loaded","active":"active","description":"Backup timer"}]' ;;
show) printf 'Id=backup.timer\nDescription=Backup timer\nUnit=backup.service\nTimersCalendar={ OnCalendar=daily ; next_elapse=@1798477200 }\nTimersMonotonic={ OnBootSec=10min ; next_elapse=@1798477200 }\nNextElapseUSecRealtime=@1798477200\nLastTriggerUSec=@1798473600\nResult=success\nUnitFileState=enabled\nActiveState=active\n' ;;
list-timers) echo '[{"unit":"backup.timer","next":1798477200000000,"last":1798473600000000,"activates":"backup.service"}]' ;;
*) exit 0;;
esac`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	timers, err := listSystemdTimers(context.Background(), "system")
	if err != nil {
		t.Fatal(err)
	}
	if len(timers) != 1 {
		t.Fatalf("timers=%+v", timers)
	}
	timer := timers[0]
	if timer["id"] != "timer:system:backup.timer" || timer["activates"] != "backup.service" || timer["result"] != "success" || timer["enabled"] != true || timer["active"] != true {
		t.Fatalf("timer=%+v", timer)
	}
	schedule := timer["schedule"].([]string)
	if len(schedule) != 2 || schedule[0] != "OnCalendar=daily" || schedule[1] != "OnBootSec=10min" {
		t.Fatalf("schedule=%v", schedule)
	}
}

func TestCronParsingAndNextRun(t *testing.T) {
	from := time.Date(2026, time.December, 31, 10, 2, 30, 0, time.Local)
	next := nextCronRun("*/5 * * * *", from)
	if next.IsZero() || next.Hour() != 10 || next.Minute() != 5 {
		t.Fatalf("next=%v", next)
	}
	jobs := parseCronJobs("MAILTO=ops@example.test\n*/5 * * * * root /usr/bin/backup\n@daily backup /usr/bin/report\n@reboot root /usr/bin/startup\n", "/etc/crontab", true, from)
	if len(jobs) != 3 {
		t.Fatalf("jobs=%+v", jobs)
	}
	if jobs[0]["user"] != "root" || jobs[0]["command"] != "/usr/bin/backup" || jobs[0]["nextAt"] == nil {
		t.Fatalf("job=%+v", jobs[0])
	}
	if jobs[2]["schedule"] != "@reboot" || jobs[2]["nextAt"] != nil {
		t.Fatalf("reboot=%+v", jobs[2])
	}
	if !strings.Contains(timerRule("{ OnUnitActiveUSec=1h ; next_elapse=@123 }"), "OnUnitActiveSec=1h") {
		t.Fatal("timer monotonic rule was not normalized")
	}
}

func TestSystemdUserScopeEnvironment(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	env := systemdScopeEnv("user")
	joined := strings.Join(env, "\n")
	want := filepath.Join("/run/user", itoa(os.Getuid()), "bus")
	if !strings.Contains(joined, "XDG_RUNTIME_DIR=/run/user/") || !strings.Contains(joined, "DBUS_SESSION_BUS_ADDRESS=unix:path="+want) {
		t.Fatalf("env=%s", joined)
	}
}
func itoa(n int) string { return strconv.Itoa(n) }

func TestSystemdServiceHelpers(t *testing.T) {
	cases := map[string]string{"active/running": "running", "active/exited": "exited", "activating/start": "restarting", "failed/failed": "failed", "inactive/dead": "stopped"}
	for key, want := range cases {
		parts := strings.Split(key, "/")
		if got := systemdUnitStatus(parts[0], parts[1]); got != want {
			t.Fatalf("%s => %s want %s", key, got, want)
		}
	}
	if got := unescapeSystemdUnit("app\\x2dworker.service"); got != "app-worker.service" {
		t.Fatalf("unescaped=%q", got)
	}
	if pct, ok := systemdCPUPercent("unit", 100); ok || pct != 0 {
		t.Fatal("first CPU sample should not report a percentage")
	}
	if pct, ok := systemdCPUPercent("unit", 200); !ok || pct < 0 {
		t.Fatalf("second CPU sample pct=%v ok=%v", pct, ok)
	}
}
