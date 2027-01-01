package httpserver

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	coremcp "github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/mcp"
	"github.com/google/uuid"
)

func consoleNow() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

// readConsoleBody decodes one bounded JSON object and answers 400 otherwise.
func readConsoleBody(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	var body map[string]any
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
	if decoder.Decode(&body) != nil || body == nil || decoder.Decode(&struct{}{}) != io.EOF {
		writeDashboardError(w, http.StatusBadRequest, "Body JSON tidak valid.")
		return nil, false
	}
	return body, true
}

func writeConsoleStatus(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeDashboardError(w, http.StatusMethodNotAllowed, "Method not allowed")
}

// positiveInt mirrors the Console's Number(value) || fallback parsing.
func positiveInt(value string, fallback int) int {
	n, err := strconv.Atoi(value)
	if err != nil || n == 0 {
		return fallback
	}
	return max(n, 1)
}

// serveConnections handles GET /api/mcp/connections.
func serveConnections(w http.ResponseWriter, r *http.Request, db *sql.DB) {
	q := r.URL.Query()
	page, size := positiveInt(q.Get("page"), 1), min(positiveInt(q.Get("pageSize"), 50), 200)
	// Keeps the offset from overflowing.
	page = min(page, 1<<30)
	where, args := []string{"1=1"}, []any{}
	if q.Get("active") == "1" {
		where = append(where, "c.disconnected_at IS NULL")
	}
	search := []rune(strings.TrimSpace(q.Get("query")))
	if len(search) > 100 {
		search = search[:100]
	}
	if len(search) > 0 {
		where = append(where, "instr(lower(coalesce(c.client_name,'')||' '||coalesce(c.user_agent,'')||' '||coalesce(o.client_name,'')||' '||coalesce(c.remote_address,'')), ?) > 0")
		args = append(args, strings.ToLower(string(search)))
	}
	from := " FROM mcp_connections c LEFT JOIN oauth_clients o ON o.client_id=c.oauth_client_id WHERE " + strings.Join(where, " AND ")
	fail := func() { writeDashboardError(w, http.StatusServiceUnavailable, "connections unavailable") }
	var total int
	if err := db.QueryRowContext(r.Context(), "SELECT count(*)"+from, args...).Scan(&total); err != nil {
		fail()
		return
	}
	rows, err := db.QueryContext(r.Context(), `SELECT c.id,c.transport,c.client_name,c.client_version,c.protocol_version,c.user_agent,c.origin,c.remote_address,c.auth,c.oauth_client_id,o.client_name,c.connected_at,c.last_activity_at,c.disconnected_at,c.close_reason,
	(SELECT count(*) FROM tool_call_logs l WHERE l.session_id=c.id)`+from+" ORDER BY c.connected_at DESC LIMIT ? OFFSET ?", append(args, size, (page-1)*size)...)
	if err != nil {
		fail()
		return
	}
	defer rows.Close()
	connections := []map[string]any{}
	for rows.Next() {
		var id, transport, auth, connected, activity string
		var client, version, protocol, agent, origin, remote, oauthID, oauthName, disconnected, reason *string
		var calls int
		if err := rows.Scan(&id, &transport, &client, &version, &protocol, &agent, &origin, &remote, &auth, &oauthID, &oauthName, &connected, &activity, &disconnected, &reason, &calls); err != nil {
			fail()
			return
		}
		active := disconnected == nil
		connections = append(connections, map[string]any{"id": id, "transport": transport, "clientName": client, "clientVersion": version, "protocolVersion": protocol, "userAgent": agent, "origin": origin, "remoteAddress": remote, "auth": auth, "oauthClientId": oauthID, "oauthClientName": oauthName, "connectedAt": connected, "lastActivityAt": activity, "disconnectedAt": disconnected, "closeReason": reason, "toolCalls": calls, "active": active})
	}
	if rows.Err() != nil {
		fail()
		return
	}
	writeDashboardJSON(w, map[string]any{"connections": connections, "total": total, "page": page, "pageSize": size, "pages": max(1, (total+size-1)/size), "active": func() int {
		n := 0
		for _, c := range connections {
			if c["active"] == true {
				n++
			}
		}
		return n
	}()})
}

// serveShortcuts handles GET/POST /api/shortcuts and PATCH/DELETE /api/shortcuts/:id.
func serveShortcuts(w http.ResponseWriter, r *http.Request, db *sql.DB, id string) {
	unavailable := func() { writeDashboardError(w, http.StatusServiceUnavailable, "shortcuts unavailable") }
	allow, ok := "GET, POST", r.Method == http.MethodGet || r.Method == http.MethodPost
	if id != "" {
		allow, ok = "PATCH, DELETE", r.Method == http.MethodPatch || r.Method == http.MethodDelete
	}
	if !ok {
		methodNotAllowed(w, allow)
		return
	}
	if r.Method == http.MethodGet {
		rows, err := db.QueryContext(r.Context(), "SELECT id,name,keys,created_at,updated_at FROM keyboard_shortcuts ORDER BY name")
		if err != nil {
			unavailable()
			return
		}
		defer rows.Close()
		list := []map[string]any{}
		for rows.Next() {
			var sid, name, keys, created, updated string
			if rows.Scan(&sid, &name, &keys, &created, &updated) != nil {
				unavailable()
				return
			}
			list = append(list, map[string]any{"id": sid, "name": name, "keys": keys, "createdAt": created, "updatedAt": updated})
		}
		if rows.Err() != nil {
			unavailable()
			return
		}
		writeDashboardJSON(w, map[string]any{"shortcuts": list})
		return
	}
	var name, keys, created string
	if id != "" {
		err := db.QueryRowContext(r.Context(), "SELECT name,keys,created_at FROM keyboard_shortcuts WHERE id=?", id).Scan(&name, &keys, &created)
		if err == sql.ErrNoRows {
			writeDashboardError(w, http.StatusNotFound, "Shortcut tidak ditemukan.")
			return
		}
		if err != nil {
			unavailable()
			return
		}
	}
	if r.Method == http.MethodDelete {
		if _, err := db.ExecContext(r.Context(), "DELETE FROM keyboard_shortcuts WHERE id=?", id); err != nil {
			unavailable()
			return
		}
		writeDashboardJSON(w, map[string]any{"deleted": true})
		return
	}
	body, ok := readConsoleBody(w, r)
	if !ok {
		return
	}
	if value, present := body["name"]; present || id == "" {
		text, _ := value.(string)
		name = strings.TrimSpace(text)
		if name == "" || len([]rune(name)) > 64 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			writeDashboardError(w, http.StatusBadRequest, "Nama shortcut wajib diisi, maksimal 64 karakter.")
			return
		}
	}
	if value, present := body["keys"]; present || id == "" {
		text, _ := value.(string)
		parts := strings.Split(strings.ToLower(strings.TrimSpace(text)), "+")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		keys = strings.Join(parts, "+")
		if keys == "" || len(keys) > 64 || coremcp.ValidateShortcut(keys) != nil {
			writeDashboardError(w, http.StatusBadRequest, "Kombinasi tombol tidak valid. Contoh: super+enter.")
			return
		}
	}
	var clash int
	if err := db.QueryRowContext(r.Context(), "SELECT count(*) FROM keyboard_shortcuts WHERE lower(name)=lower(?) AND id<>?", name, id).Scan(&clash); err != nil {
		unavailable()
		return
	}
	if clash > 0 {
		writeDashboardError(w, http.StatusConflict, "Nama shortcut sudah dipakai.")
		return
	}
	now, status := consoleNow(), http.StatusOK
	var err error
	if id == "" {
		id, created, status = uuid.NewString(), now, http.StatusCreated
		_, err = db.ExecContext(r.Context(), "INSERT INTO keyboard_shortcuts(id,name,keys,created_at,updated_at) VALUES(?,?,?,?,?)", id, name, keys, now, now)
	} else {
		_, err = db.ExecContext(r.Context(), "UPDATE keyboard_shortcuts SET name=?,keys=?,updated_at=? WHERE id=?", name, keys, now, id)
	}
	if err != nil {
		unavailable()
		return
	}
	writeConsoleStatus(w, status, map[string]any{"shortcut": map[string]any{"id": id, "name": name, "keys": keys, "createdAt": created, "updatedAt": now}})
}
