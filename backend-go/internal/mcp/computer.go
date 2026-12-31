package mcp

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/controlplane"
)

func computerToolDefinitions() []Tool {
	return []Tool{
		newTool("keyboard_type", "Type ASCII text into the focused desktop window using ydotool on Linux; wtype/xdotool are fallback only when ydotool is unavailable.", map[string]ToolField{"text": {Type: "string", Required: true, Description: "Text to type, 1–4000 characters."}}),
		newTool("keyboard_shortcut", "Press a real desktop keyboard shortcut using ydotool key events. Compositor binds are handled by the desktop.", map[string]ToolField{"shortcut": {Type: "string", Required: true, Description: "Shortcut such as ctrl+shift+t or super+enter."}}),
		newTool("mouse_move", "Move the desktop pointer using ydotool (xdotool fallback only when ydotool is unavailable).", map[string]ToolField{"x": {Type: "integer", Required: true, Minimum: intPtr(-32768), Maximum: intPtr(32767)}, "y": {Type: "integer", Required: true, Minimum: intPtr(-32768), Maximum: intPtr(32767)}, "relative": {Type: "boolean", Default: false}}),
		newTool("mouse_click", "Click the desktop mouse at the current pointer position.", map[string]ToolField{"button": {Type: "string", Enum: []string{"left", "right", "middle"}, Default: "left"}, "clicks": {Type: "integer", Minimum: intPtr(1), Maximum: intPtr(3), Default: 1}}),
		newTool("mouse_scroll", "Scroll the desktop mouse wheel at the current pointer position.", map[string]ToolField{"direction": {Type: "string", Required: true, Enum: []string{"up", "down", "left", "right"}}, "amount": {Type: "integer", Minimum: intPtr(1), Maximum: intPtr(50), Default: 3}}),
		newTool("shortcut", "List, add, run, or remove a saved desktop keyboard shortcut. Running a saved shortcut still passes keyboard_shortcut policy.", map[string]ToolField{"action": {Type: "string", Required: true, Enum: []string{"list", "add", "run", "remove"}}, "name": {Type: "string"}, "keys": {Type: "string"}}),
	}
}

func desktopEnvironment() map[string]string {
	env := map[string]string{}
	for _, entry := range os.Environ() {
		if i := strings.IndexByte(entry, '='); i > 0 {
			env[entry[:i]] = entry[i+1:]
		}
	}
	if env["XDG_RUNTIME_DIR"] == "" {
		env["XDG_RUNTIME_DIR"] = filepath.Join("/run/user", strconv.Itoa(os.Getuid()))
	}
	if env["WAYLAND_DISPLAY"] == "" && strings.ToLower(env["XDG_SESSION_TYPE"]) != "x11" {
		if entries, err := os.ReadDir(env["XDG_RUNTIME_DIR"]); err == nil {
			names := []string{}
			for _, entry := range entries {
				if !entry.IsDir() && regexp.MustCompile(`^wayland-[0-9]+$`).MatchString(entry.Name()) {
					names = append(names, entry.Name())
				}
			}
			sort.Slice(names, func(i, j int) bool {
				a, _ := strconv.Atoi(strings.TrimPrefix(names[i], "wayland-"))
				b, _ := strconv.Atoi(strings.TrimPrefix(names[j], "wayland-"))
				return a < b
			})
			if len(names) > 0 {
				env["WAYLAND_DISPLAY"] = names[0]
			}
		}
	}
	return env
}
func inputBinary(name string) string {
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	if name == "ydotool" {
		if home, err := os.UserHomeDir(); err == nil {
			candidate := filepath.Join(home, ".toolsmith", "bin", "ydotool")
			if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
				return candidate
			}
		}
	}
	return ""
}
func ydotoolSocket() string {
	if inputBinary("ydotool") == "" {
		return ""
	}
	env := desktopEnvironment()
	candidates := []string{}
	if socket := env["YDOTOOL_SOCKET"]; socket != "" {
		candidates = append(candidates, socket)
	} else {
		if runtimeDir := env["XDG_RUNTIME_DIR"]; runtimeDir != "" {
			candidates = append(candidates, filepath.Join(runtimeDir, ".ydotool_socket"))
		}
		candidates = append(candidates, "/tmp/.ydotool_socket")
	}
	if runtime.GOOS != "linux" {
		return ""
	}
	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
		if err == nil && info.Mode()&os.ModeSocket != 0 && info.Mode().Perm()&0o200 != 0 {
			return candidate
		}
	}
	return ""
}
func runInput(ctx context.Context, name string, args ...string) error {
	path := inputBinary(name)
	if path == "" {
		return fmt.Errorf("%s is unavailable; install/configure ydotool daemon for Linux desktop input", name)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	envMap := desktopEnvironment()
	if name == "ydotool" {
		socket := ydotoolSocket()
		if socket == "" {
			return fmt.Errorf("ydotool daemon socket is unavailable")
		}
		envMap["YDOTOOL_SOCKET"] = socket
	}
	cmd.Env = make([]string, 0, len(envMap))
	for key, value := range envMap {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s failed: %s: %w", name, strings.TrimSpace(string(output)), err)
	}
	return nil
}

func inputBackend() string {
	if ydotoolSocket() != "" {
		return "ydotool"
	}
	env := desktopEnvironment()
	typeName := strings.ToLower(env["XDG_SESSION_TYPE"])
	if typeName != "wayland" && typeName != "x11" {
		if env["WAYLAND_DISPLAY"] != "" {
			typeName = "wayland"
		} else if env["DISPLAY"] != "" {
			typeName = "x11"
		}
	}
	desktop := strings.ToLower(env["XDG_CURRENT_DESKTOP"])
	virtualKeyboard := !strings.Contains(desktop, "gnome") && !strings.Contains(desktop, "kde")
	if typeName != "x11" && virtualKeyboard && env["WAYLAND_DISPLAY"] != "" {
		if _, err := exec.LookPath("wtype"); err == nil {
			return "wtype"
		}
	}
	if typeName == "x11" && env["DISPLAY"] != "" {
		if _, err := exec.LookPath("xdotool"); err == nil {
			return "xdotool"
		}
	}
	return ""
}
func mouseBackend() string {
	if ydotoolSocket() != "" {
		return "ydotool"
	}
	env := desktopEnvironment()
	typeName := strings.ToLower(env["XDG_SESSION_TYPE"])
	if typeName != "x11" && typeName != "wayland" {
		if env["WAYLAND_DISPLAY"] != "" {
			typeName = "wayland"
		} else if env["DISPLAY"] != "" {
			typeName = "x11"
		}
	}
	if typeName == "x11" && env["DISPLAY"] != "" {
		if _, err := exec.LookPath("xdotool"); err == nil {
			return "xdotool"
		}
	}
	return ""
}

func keyboardTypeTool(ctx context.Context, args map[string]any) (any, error) {
	value, err := stringArg(args, "text", true)
	if err != nil {
		return nil, err
	}
	if len(value) == 0 || len(value) > 4000 {
		return nil, fmt.Errorf("text must contain 1–4000 characters")
	}
	backend := inputBackend()
	if backend == "" {
		return nil, fmt.Errorf("no desktop keyboard backend available; configure ydotool")
	}
	if backend == "ydotool" {
		if strings.IndexFunc(value, func(r rune) bool { return r > 127 }) >= 0 {
			return nil, fmt.Errorf("ydotool can only type ASCII text")
		}
		err = runInput(ctx, "ydotool", "type", "--escape=0", "--key-delay=5", "--key-hold=5", "--", value)
	} else if backend == "wtype" {
		err = runInput(ctx, "wtype", "--", value)
	} else {
		err = runInput(ctx, "xdotool", "type", "--clearmodifiers", "--", value)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"typed": true, "backend": backend, "characters": len([]rune(value))}, nil
}

var keyCodes = map[string]int{
	"escape": 1, "esc": 1, "enter": 28, "return": 28, "tab": 15, "space": 57, "backspace": 14, "delete": 111, "del": 111, "insert": 110, "home": 102, "end": 107, "pageup": 104, "prior": 104, "pagedown": 109, "next": 109, "up": 103, "down": 108, "left": 105, "right": 106,
	"minus": 12, "equal": 13, "comma": 51, "period": 52, "slash": 53, "backslash": 43, "semicolon": 39, "apostrophe": 40, "bracketleft": 26, "bracketright": 27, "grave": 41,
	"a": 30, "b": 48, "c": 46, "d": 32, "e": 18, "f": 33, "g": 34, "h": 35, "i": 23, "j": 36, "k": 37, "l": 38, "m": 50, "n": 49, "o": 24, "p": 25, "q": 16, "r": 19, "s": 31, "t": 20, "u": 22, "v": 47, "w": 17, "x": 45, "y": 21, "z": 44,
	"0": 11, "1": 2, "2": 3, "3": 4, "4": 5, "5": 6, "6": 7, "7": 8, "8": 9, "9": 10, "f1": 59, "f2": 60, "f3": 61, "f4": 62, "f5": 63, "f6": 64, "f7": 65, "f8": 66, "f9": 67, "f10": 68, "f11": 87, "f12": 88,
}
var modifierCodes = map[string]int{"ctrl": 29, "control": 29, "alt": 56, "shift": 42, "super": 125, "meta": 125, "win": 125, "cmd": 125}

func parseShortcutKeys(shortcut string) ([]string, string, error) {
	raw := strings.TrimSpace(shortcut)
	if raw == "" {
		return nil, "", fmt.Errorf("shortcut must not be empty")
	}
	parts := []string{}
	if strings.HasSuffix(raw, "++") {
		parts = append(strings.Split(strings.TrimSuffix(raw, "++"), "+"), "+")
	} else {
		parts = strings.Split(raw, "+")
	}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	if len(parts) == 0 {
		return nil, "", fmt.Errorf("shortcut is empty")
	}
	mods := []string{}
	seen := map[string]bool{}
	for _, part := range parts[:len(parts)-1] {
		code, ok := modifierCodes[strings.ToLower(part)]
		if !ok {
			return nil, "", fmt.Errorf("unknown shortcut modifier %q", part)
		}
		canonical := map[int]string{29: "ctrl", 56: "alt", 42: "shift", 125: "super"}[code]
		if !seen[canonical] {
			mods = append(mods, canonical)
			seen[canonical] = true
		}
	}
	key := parts[len(parts)-1]
	lower := strings.ToLower(key)
	if len(key) == 1 {
		plain := map[string]string{" ": "space", "-": "minus", "=": "equal", "[": "bracketleft", "]": "bracketright", "\\": "backslash", ";": "semicolon", "'": "apostrophe", ",": "comma", ".": "period", "/": "slash", "`": "grave", "+": "equal"}
		shifted := map[string]string{"!": "1", "@": "2", "#": "3", "$": "4", "%": "5", "^": "6", "&": "7", "*": "8", "(": "9", ")": "0", "_": "minus", "+": "equal", "{": "bracketleft", "}": "bracketright", "|": "backslash", ":": "semicolon", "\"": "apostrophe", "<": "comma", ">": "period", "?": "slash", "~": "grave"}
		if mapped, ok := shifted[key]; ok {
			lower = mapped
			if !seen["shift"] {
				mods = append(mods, "shift")
				seen["shift"] = true
			}
		} else if mapped, ok := plain[key]; ok {
			lower = mapped
		} else if key >= "A" && key <= "Z" {
			lower = strings.ToLower(key)
			if !seen["shift"] {
				mods = append(mods, "shift")
				seen["shift"] = true
			}
		}
	}
	if _, ok := keyCodes[lower]; !ok {
		return nil, "", fmt.Errorf("unknown or unsupported shortcut key %q", key)
	}
	return mods, lower, nil
}
func shortcutEvents(shortcut string) ([]string, error) {
	mods, key, err := parseShortcutKeys(shortcut)
	if err != nil {
		return nil, err
	}
	code := keyCodes[key]
	out := []string{}
	for _, mod := range mods {
		out = append(out, fmt.Sprintf("%d:1", modifierCodes[mod]))
	}
	out = append(out, fmt.Sprintf("%d:1", code), fmt.Sprintf("%d:0", code))
	for i := len(mods) - 1; i >= 0; i-- {
		out = append(out, fmt.Sprintf("%d:0", modifierCodes[mods[i]]))
	}
	return out, nil
}
func keyboardShortcutTool(ctx context.Context, args map[string]any) (any, error) {
	shortcut, err := stringArg(args, "shortcut", true)
	if err != nil {
		return nil, err
	}
	if len(shortcut) > 64 {
		return nil, fmt.Errorf("shortcut must be at most 64 characters")
	}
	backend := inputBackend()
	if backend == "" {
		return nil, fmt.Errorf("no desktop keyboard backend available; configure ydotool")
	}
	if backend == "ydotool" {
		events, e := shortcutEvents(shortcut)
		if e != nil {
			return nil, e
		}
		argv := append([]string{"key"}, events...)
		err = runInput(ctx, "ydotool", argv...)
	} else {
		mods, key, e := parseShortcutKeys(shortcut)
		if e != nil {
			return nil, e
		}
		if backend == "xdotool" {
			combo := append([]string{}, mods...)
			combo = append(combo, key)
			err = runInput(ctx, "xdotool", "key", "--clearmodifiers", strings.Join(combo, "+"))
		} else {
			names := map[string]string{"ctrl": "ctrl", "alt": "alt", "shift": "shift", "super": "logo"}
			argv := []string{}
			for _, mod := range mods {
				argv = append(argv, "-M", names[mod])
			}
			keyNames := map[string]string{"enter": "Return", "return": "Return", "esc": "Escape", "escape": "Escape", "space": "space", "tab": "Tab", "backspace": "BackSpace", "delete": "Delete", "del": "Delete", "insert": "Insert", "home": "Home", "end": "End", "pageup": "Prior", "pagedown": "Next", "up": "Up", "down": "Down", "left": "Left", "right": "Right"}
			if v, ok := keyNames[key]; ok {
				key = v
			}
			argv = append(argv, "-k", key)
			for i := len(mods) - 1; i >= 0; i-- {
				argv = append(argv, "-m", names[mods[i]])
			}
			err = runInput(ctx, "wtype", argv...)
		}
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"pressed": true, "backend": backend, "shortcut": shortcut}, nil
}
func intNumber(args map[string]any, name string, fallback, min, max int) (int, error) {
	return intArg(args, name, fallback, min, max)
}
func mouseMoveTool(ctx context.Context, args map[string]any) (any, error) {
	x, e := intNumber(args, "x", 0, -32768, 32767)
	if e != nil {
		return nil, e
	}
	y, e := intNumber(args, "y", 0, -32768, 32767)
	if e != nil {
		return nil, e
	}
	rel, e := boolArg(args, "relative", false)
	if e != nil {
		return nil, e
	}
	backend := mouseBackend()
	if backend == "" {
		return nil, fmt.Errorf("no desktop mouse backend available; configure ydotool")
	}
	if backend == "ydotool" {
		if !rel && (x < 0 || y < 0) {
			return nil, fmt.Errorf("absolute x and y must not be negative with ydotool")
		}
		argv := []string{"mousemove"}
		if !rel {
			argv = append(argv, "--absolute")
		}
		argv = append(argv, "-x", strconv.Itoa(x), "-y", strconv.Itoa(y))
		e = runInput(ctx, "ydotool", argv...)
	} else if backend == "xdotool" {
		mode := "mousemove"
		if rel {
			mode = "mousemove_relative"
		}
		e = runInput(ctx, "xdotool", mode, "--", strconv.Itoa(x), strconv.Itoa(y))
	} else {
		return nil, fmt.Errorf("wtype does not support mouse input")
	}
	if e != nil {
		return nil, e
	}
	return map[string]any{"moved": true, "backend": backend, "x": x, "y": y, "relative": rel}, nil
}
func mouseClickTool(ctx context.Context, args map[string]any) (any, error) {
	button, e := stringArg(args, "button", false)
	if e != nil {
		return nil, e
	}
	if button == "" {
		button = "left"
	}
	clicks, e := intNumber(args, "clicks", 1, 1, 3)
	if e != nil {
		return nil, e
	}
	codes := map[string]string{"left": "0xC0", "right": "0xC1", "middle": "0xC2"}
	xd := map[string]string{"left": "1", "right": "3", "middle": "2"}
	if _, ok := codes[button]; !ok {
		return nil, fmt.Errorf("invalid mouse button")
	}
	backend := mouseBackend()
	if backend == "ydotool" {
		e = runInput(ctx, "ydotool", "click", fmt.Sprintf("--repeat=%d", clicks), codes[button])
	} else if backend == "xdotool" {
		e = runInput(ctx, "xdotool", "click", "--repeat", strconv.Itoa(clicks), xd[button])
	} else {
		return nil, fmt.Errorf("no desktop mouse backend available")
	}
	if e != nil {
		return nil, e
	}
	return map[string]any{"clicked": true, "backend": backend, "button": button, "clicks": clicks}, nil
}
func mouseScrollTool(ctx context.Context, args map[string]any) (any, error) {
	dir, e := stringArg(args, "direction", true)
	if e != nil {
		return nil, e
	}
	amount, e := intNumber(args, "amount", 3, 1, 50)
	if e != nil {
		return nil, e
	}
	wheel := map[string][2]int{"up": {0, 1}, "down": {0, -1}, "left": {-1, 0}, "right": {1, 0}}
	w, ok := wheel[dir]
	if !ok {
		return nil, fmt.Errorf("invalid scroll direction")
	}
	backend := mouseBackend()
	if backend == "ydotool" {
		e = runInput(ctx, "ydotool", "mousemove", "--wheel", "-x", strconv.Itoa(w[0]*amount), "-y", strconv.Itoa(w[1]*amount))
	} else if backend == "xdotool" {
		button := map[string]string{"up": "4", "down": "5", "left": "6", "right": "7"}[dir]
		e = runInput(ctx, "xdotool", "click", "--repeat", strconv.Itoa(amount), button)
	} else {
		return nil, fmt.Errorf("no desktop mouse backend available")
	}
	if e != nil {
		return nil, e
	}
	return map[string]any{"scrolled": true, "backend": backend, "direction": dir, "amount": amount}, nil
}

func savedShortcutTool(ctx context.Context, c ToolConfig, args map[string]any) (any, error) {
	action, e := stringArg(args, "action", true)
	if e != nil {
		return nil, e
	}
	if c.DB == nil {
		return nil, fmt.Errorf("shortcut storage unavailable")
	}
	if action == "list" {
		rows, e := c.DB.QueryContext(ctx, "SELECT name, keys FROM keyboard_shortcuts ORDER BY name")
		if e != nil {
			return nil, e
		}
		defer rows.Close()
		items := []map[string]string{}
		for rows.Next() {
			var n, k string
			if e = rows.Scan(&n, &k); e != nil {
				return nil, e
			}
			items = append(items, map[string]string{"name": n, "keys": k})
		}
		return map[string]any{"shortcuts": items}, rows.Err()
	}
	name, e := stringArg(args, "name", true)
	if e != nil {
		return nil, e
	}
	if len(name) > 64 || strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("name must be 1–64 characters")
	}
	if action == "add" {
		keys, e := stringArg(args, "keys", true)
		if e != nil {
			return nil, e
		}
		if len(keys) > 64 {
			return nil, fmt.Errorf("keys must be at most 64 characters")
		}
		if _, e = shortcutEvents(keys); e != nil {
			return nil, e
		}
		id := fmt.Sprintf("shortcut-%d", time.Now().UnixNano())
		_, e = c.DB.ExecContext(ctx, "INSERT INTO keyboard_shortcuts(id,name,keys,created_at,updated_at) VALUES(?,?,?,?,?)", id, name, strings.ToLower(keys), time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano))
		if e != nil {
			return nil, e
		}
		return map[string]any{"saved": true, "name": name, "keys": strings.ToLower(keys)}, nil
	}
	var id, keys string
	e = c.DB.QueryRowContext(ctx, "SELECT id,keys FROM keyboard_shortcuts WHERE lower(name)=lower(?)", name).Scan(&id, &keys)
	if e == sql.ErrNoRows {
		return nil, fmt.Errorf("no saved shortcut named %q", name)
	}
	if e != nil {
		return nil, e
	}
	if action == "remove" {
		_, e = c.DB.ExecContext(ctx, "DELETE FROM keyboard_shortcuts WHERE id=?", id)
		return map[string]any{"removed": e == nil, "name": name}, e
	}
	if action != "run" {
		return nil, fmt.Errorf("unsupported shortcut action")
	}
	if c.Policy == nil {
		return nil, fmt.Errorf("keyboard shortcut policy unavailable")
	}
	policy, err := c.Policy.Policy(ctx, "keyboard_shortcut", "medium")
	if err != nil {
		return nil, err
	}
	if !policy.Exposed {
		return nil, fmt.Errorf("keyboard_shortcut is not exposed")
	}
	callArgs := map[string]any{"shortcut": keys}
	decision := c.Policy.Decide(policy, callArgs)
	if decision == controlplane.ActionBlock {
		return nil, fmt.Errorf("keyboard_shortcut is blocked by policy")
	}
	if decision == controlplane.ActionApproval {
		approved, status, approvalErr := c.Policy.RequestApproval(ctx, "keyboard_shortcut", callArgs, "medium", "", "saved-shortcut-run", "Running a saved desktop shortcut requires approval.", 10*time.Minute)
		if approvalErr != nil {
			return nil, approvalErr
		}
		if !approved {
			return nil, fmt.Errorf("keyboard_shortcut approval %s", status)
		}
	}
	return keyboardShortcutTool(ctx, callArgs)
}
