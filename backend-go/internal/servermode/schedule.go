package servermode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type listedTimer struct {
	Unit      string `json:"unit"`
	Next      int64  `json:"next"`
	Last      int64  `json:"last"`
	Activates string `json:"activates"`
}
type listedUnit struct {
	Unit        string `json:"unit"`
	Load        string `json:"load"`
	Active      string `json:"active"`
	Description string `json:"description"`
}

func systemdScopeArgs(scope string) []string {
	if scope == "user" {
		return []string{"--user"}
	}
	return nil
}
func systemdScopeEnv(scope string) []string {
	env := append([]string{}, os.Environ()...)
	if scope != "user" {
		return env
	}
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		runtimeDir = filepath.Join("/run/user", strconv.Itoa(os.Getuid()))
	}
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		env = append(env, "XDG_RUNTIME_DIR="+runtimeDir)
	}
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		env = append(env, "DBUS_SESSION_BUS_ADDRESS=unix:path="+filepath.Join(runtimeDir, "bus"))
	}
	return env
}
func parseShowMulti(raw string) []map[string][]string {
	blocks := []map[string][]string{}
	current := map[string][]string{}
	for _, line := range strings.Split(raw, "\n") {
		if strings.TrimSpace(line) == "" {
			if len(current) > 0 {
				blocks = append(blocks, current)
				current = map[string][]string{}
			}
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if ok && key != "" {
			current[key] = append(current[key], value)
		}
	}
	if len(current) > 0 {
		blocks = append(blocks, current)
	}
	return blocks
}
func systemdTimeValue(value string) string {
	if strings.HasPrefix(value, "@") {
		seconds, err := strconv.ParseInt(strings.TrimPrefix(value, "@"), 10, 64)
		if err == nil && seconds > 0 {
			return time.Unix(seconds, 0).UTC().Format(time.RFC3339Nano)
		}
	}
	for _, layout := range []string{"Mon 2006-01-02 15:04:05 MST", "Mon 2006-01-02 15:04:05 UTC", "2006-01-02 15:04:05 MST"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC().Format(time.RFC3339Nano)
		}
	}
	return ""
}
func timerRule(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "{") {
		value = strings.TrimSpace(strings.TrimPrefix(value, "{"))
	}
	if i := strings.Index(value, ";"); i >= 0 {
		value = value[:i]
	}
	value = strings.TrimSpace(strings.TrimSuffix(value, "}"))
	return strings.Replace(value, "USec=", "Sec=", 1)
}
func listSystemdTimers(ctx context.Context, scope string) ([]map[string]any, error) {
	base := systemdScopeArgs(scope)
	env := systemdScopeEnv(scope)
	listed, err := runWithEnv(ctx, 5*time.Second, env, "systemctl", append(append([]string{}, base...), "list-units", "--type=timer", "--all", "--output=json", "--no-pager", "--plain")...)
	if err != nil {
		if scope == "user" && (strings.Contains(err.Error(), "bus") || strings.Contains(err.Error(), "XDG_RUNTIME_DIR")) {
			return []map[string]any{}, nil
		}
		return nil, err
	}
	var units []listedUnit
	if err := jsonUnmarshal([]byte(listed), &units); err != nil {
		return nil, err
	}
	filtered := []listedUnit{}
	for _, u := range units {
		if u.Load == "loaded" {
			filtered = append(filtered, u)
		}
	}
	if len(filtered) == 0 {
		return []map[string]any{}, nil
	}
	names := []string{}
	for _, u := range filtered {
		names = append(names, u.Unit)
	}
	props := "Id,Description,Unit,TimersCalendar,TimersMonotonic,NextElapseUSecRealtime,LastTriggerUSec,Result,UnitFileState,ActiveState"
	showArgs := append(append([]string{}, base...), "show", "--no-pager", "--timestamp=unix", "-p", props)
	showArgs = append(showArgs, names...)
	shown, showErr := runWithEnv(ctx, 8*time.Second, env, "systemctl", showArgs...)
	if showErr != nil && strings.Contains(strings.ToLower(showErr.Error()), "timestamp") {
		showArgs = append(append([]string{}, base...), "show", "--no-pager", "-p", props)
		showArgs = append(showArgs, names...)
		shown, showErr = runWithEnv(ctx, 8*time.Second, env, "systemctl", showArgs...)
	}
	if showErr != nil {
		return nil, showErr
	}
	blocks := map[string]map[string][]string{}
	for _, b := range parseShowMulti(shown) {
		if ids := b["Id"]; len(ids) > 0 {
			blocks[ids[0]] = b
		}
	}
	timing := map[string]listedTimer{}
	timed, err := runWithEnv(ctx, 5*time.Second, env, "systemctl", append(append([]string{}, base...), "list-timers", "--all", "--output=json", "--no-pager")...)
	if err == nil {
		var rows []listedTimer
		if jsonUnmarshal([]byte(timed), &rows) == nil {
			for _, item := range rows {
				timing[item.Unit] = item
			}
		}
	}
	out := []map[string]any{}
	for _, unit := range filtered {
		block := blocks[unit.Unit]
		one := func(key string) string {
			if values := block[key]; len(values) > 0 {
				return values[0]
			}
			return ""
		}
		schedule := []string{}
		for _, key := range []string{"TimersCalendar", "TimersMonotonic"} {
			for _, value := range block[key] {
				if rule := timerRule(value); rule != "" {
					schedule = append(schedule, rule)
				}
			}
		}
		listed := timing[unit.Unit]
		next := time.UnixMicro(listed.Next).UTC().Format(time.RFC3339Nano)
		if listed.Next <= 0 {
			next = systemdTimeValue(one("NextElapseUSecRealtime"))
		}
		last := time.UnixMicro(listed.Last).UTC().Format(time.RFC3339Nano)
		if listed.Last <= 0 {
			last = systemdTimeValue(one("LastTriggerUSec"))
		}
		item := map[string]any{"kind": "timer", "id": "timer:" + scope + ":" + unit.Unit, "scope": scope, "unit": unit.Unit, "description": firstNonEmpty(one("Description"), unit.Description), "activates": firstNonEmpty(listed.Activates, one("Unit")), "schedule": schedule, "active": firstNonEmpty(one("ActiveState"), unit.Active) == "active"}
		if next != "" && listed.Next > 0 || one("NextElapseUSecRealtime") != "" {
			item["nextAt"] = next
		}
		if last != "" && listed.Last > 0 || one("LastTriggerUSec") != "" {
			item["lastAt"] = last
		}
		if value := one("Result"); value != "" {
			item["result"] = value
		}
		if value := one("UnitFileState"); value == "enabled" {
			item["enabled"] = true
		} else if value == "disabled" {
			item["enabled"] = false
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		a, _ := out[i]["nextAt"].(string)
		b, _ := out[j]["nextAt"].(string)
		if a == "" {
			a = "9"
		}
		if b == "" {
			b = "9"
		}
		return a < b
	})
	return out, nil
}
func runWithEnv(ctx context.Context, timeout time.Duration, env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return string(out), ctx.Err()
	}
	if err != nil {
		return string(out), fmt.Errorf("%s: %s", name, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}
func jsonUnmarshal(raw []byte, target any) error { return json.Unmarshal(raw, target) }
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

var cronMacros = map[string]string{"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *", "@weekly": "0 0 * * 0", "@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *"}
var monthNames = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
var weekdayNames = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

func cronField(raw string, min, max int, names []string) map[int]bool {
	out := map[int]bool{}
	for _, part := range strings.Split(strings.ToLower(raw), ",") {
		rangePart, stepText, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepText)
			if err != nil || n < 1 {
				return nil
			}
			step = n
		}
		lo, hi := min, max
		if rangePart != "*" {
			a, b, hasRange := strings.Cut(rangePart, "-")
			parse := func(value string) int {
				for i, name := range names {
					if name == value {
						if min == 1 {
							return i + 1
						}
						return i
					}
				}
				n, _ := strconv.Atoi(value)
				if max == 6 && n == 7 {
					return 0
				}
				return n
			}
			lo = parse(a)
			if hasRange {
				hi = parse(b)
			} else if !hasStep {
				hi = lo
			}
			if lo < min || lo > max || hi < min || hi > max || lo > hi {
				return nil
			}
		}
		for n := lo; n <= hi; n += step {
			out[n] = true
		}
	}
	return out
}
func nextCronRun(expression string, from time.Time) time.Time {
	expr := strings.TrimSpace(expression)
	if mapped := cronMacros[expr]; mapped != "" {
		expr = mapped
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return time.Time{}
	}
	minutes := cronField(fields[0], 0, 59, nil)
	hours := cronField(fields[1], 0, 23, nil)
	days := cronField(fields[2], 1, 31, nil)
	months := cronField(fields[3], 1, 12, monthNames)
	weekdays := cronField(fields[4], 0, 6, weekdayNames)
	if minutes == nil || hours == nil || days == nil || months == nil || weekdays == nil {
		return time.Time{}
	}
	anyDay, anyWeekday := fields[2] == "*", fields[4] == "*"
	candidate := from.Truncate(time.Minute).Add(time.Minute)
	for day := 0; day < 400; day++ {
		date := candidate.AddDate(0, 0, day)
		if !months[int(date.Month())] {
			continue
		}
		dayOK := anyDay && anyWeekday || anyDay && weekdays[int(date.Weekday())] || anyWeekday && days[date.Day()] || !anyDay && !anyWeekday && (days[date.Day()] || weekdays[int(date.Weekday())])
		if !dayOK {
			continue
		}
		for hour := 0; hour < 24; hour++ {
			if !hours[hour] {
				continue
			}
			for minute := 0; minute < 60; minute++ {
				if !minutes[minute] {
					continue
				}
				next := time.Date(date.Year(), date.Month(), date.Day(), hour, minute, 0, 0, date.Location())
				if next.After(from) {
					return next
				}
			}
		}
	}
	return time.Time{}
}
func parseCronJobs(raw, source string, systemTable bool, now time.Time) []map[string]any {
	jobs := []map[string]any{}
	for lineNumber, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.Contains(line, "=") && len(strings.Fields(line)) == 1 {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		schedule := ""
		rest := []string{}
		if strings.HasPrefix(fields[0], "@") {
			if fields[0] == "@reboot" {
				schedule = "@reboot"
				rest = fields[1:]
			} else if macro := cronMacros[fields[0]]; macro != "" {
				schedule = fields[0]
				rest = fields[1:]
			} else {
				continue
			}
		} else {
			if len(fields) < 6 {
				continue
			}
			schedule = strings.Join(fields[:5], " ")
			rest = fields[5:]
		}
		userName := ""
		if systemTable {
			if len(rest) == 0 {
				continue
			}
			userName = rest[0]
			rest = rest[1:]
		}
		command := strings.Join(rest, " ")
		if command == "" {
			continue
		}
		job := map[string]any{"kind": "cron", "id": "cron:" + source + ":" + strconv.Itoa(lineNumber+1), "source": source, "schedule": schedule, "command": command}
		if userName != "" {
			job["user"] = userName
		}
		if schedule != "@reboot" {
			if next := nextCronRun(schedule, now); !next.IsZero() {
				job["nextAt"] = next.UTC().Format(time.RFC3339Nano)
			}
		}
		jobs = append(jobs, job)
	}
	return jobs
}
func listCronJobs(ctx context.Context) ([]map[string]any, []map[string]any, []string) {
	jobs := []map[string]any{}
	folders := []map[string]any{}
	warnings := []string{}
	if raw, err := os.ReadFile("/etc/crontab"); err == nil {
		jobs = append(jobs, parseCronJobs(string(raw), "/etc/crontab", true, time.Now())...)
	} else if !os.IsNotExist(err) {
		warnings = append(warnings, "Tidak ada izin baca: /etc/crontab")
	}
	entries, _ := os.ReadDir("/etc/cron.d")
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.HasSuffix(name, "~") {
			continue
		}
		path := filepath.Join("/etc/cron.d", name)
		raw, err := os.ReadFile(path)
		if err != nil {
			if !os.IsNotExist(err) {
				warnings = append(warnings, "Tidak ada izin baca: "+path)
			}
			continue
		}
		jobs = append(jobs, parseCronJobs(string(raw), path, true, time.Now())...)
	}
	if _, err := exec.LookPath("crontab"); err == nil {
		if raw, err := run(ctx, 3*time.Second, "crontab", "-l"); err == nil {
			jobs = append(jobs, parseCronJobs(raw, "crontab -l", false, time.Now())...)
		}
	}
	for _, period := range []string{"hourly", "daily", "weekly", "monthly"} {
		path := "/etc/cron." + period
		entries, err := os.ReadDir(path)
		if err != nil {
			continue
		}
		scripts := []string{}
		for _, entry := range entries {
			if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || entry.Name() == "0anacron" {
				continue
			}
			if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
				scripts = append(scripts, entry.Name())
			}
		}
		sort.Strings(scripts)
		if len(scripts) > 0 {
			folders = append(folders, map[string]any{"path": path, "period": period, "scripts": scripts})
		}
	}
	return jobs, folders, warnings
}
func getSchedule(ctx context.Context) (map[string]any, error) {
	timers := []map[string]any{}
	warnings := []string{}
	if available("systemctl") {
		for _, scope := range []string{"system", "user"} {
			items, err := listSystemdTimers(ctx, scope)
			if err != nil {
				warnings = append(warnings, "Timer "+scope+": "+err.Error())
				continue
			}
			timers = append(timers, items...)
		}
	}
	cron, folders, cronWarnings := listCronJobs(ctx)
	warnings = append(warnings, cronWarnings...)
	return map[string]any{"timers": timers, "cron": cron, "cronFolders": folders, "warnings": warnings}, nil
}
