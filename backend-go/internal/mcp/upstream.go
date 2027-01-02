package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/cli"
)

type upstreamConfig struct {
	ID, Name, Transport                       string
	Command                                   sql.NullString
	CWD, URL, AuthType                        string
	AuthSecret                                sql.NullString
	Args, Env, Headers, ReadRoots, WriteRoots string
	TimeoutMS                                 int
	Enabled                                   bool
}

type upstreamToolInfo struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations"`
}
type upstreamResult struct {
	Content           []map[string]any `json:"content"`
	StructuredContent map[string]any   `json:"structuredContent,omitempty"`
	IsError           bool             `json:"isError,omitempty"`
}
type upstreamClient interface {
	List(context.Context) ([]upstreamToolInfo, error)
	Call(context.Context, string, map[string]any) (upstreamResult, error)
	Close() error
}
type upstreamEntry struct {
	config upstreamConfig
	client upstreamClient
	tools  []upstreamToolInfo
}
type upstreamManager struct {
	registerMu sync.Mutex
	connectMu  sync.Mutex
	mu         sync.Mutex
	db         *sql.DB
	clients    map[string]*upstreamEntry
}

func newUpstreamManager(db *sql.DB) *upstreamManager {
	return &upstreamManager{db: db, clients: map[string]*upstreamEntry{}}
}
func (m *upstreamManager) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, e := range m.clients {
		_ = e.client.Close()
		delete(m.clients, id)
	}
}
func (m *upstreamManager) loadConfig(ctx context.Context, id string) (upstreamConfig, error) {
	var c upstreamConfig
	var command, args, env, cwd, endpoint, authType, secret, headers, readRoots, writeRoots sql.NullString
	err := m.db.QueryRowContext(ctx, `SELECT id,name,transport,command,args,env,cwd,url,auth_type,auth_secret,headers,read_roots,write_roots,timeout_ms,enabled FROM upstream_servers WHERE id=?`, id).Scan(&c.ID, &c.Name, &c.Transport, &command, &args, &env, &cwd, &endpoint, &authType, &secret, &headers, &readRoots, &writeRoots, &c.TimeoutMS, &c.Enabled)
	if err != nil {
		return c, err
	}
	c.Command = command
	c.Args = args.String
	c.Env = env.String
	c.Headers = headers.String
	c.ReadRoots = readRoots.String
	c.WriteRoots = writeRoots.String
	c.CWD = cwd.String
	c.URL = endpoint.String
	c.AuthType = authType.String
	c.AuthSecret = secret
	if c.AuthSecret.Valid {
		plain, e := decryptUpstreamSecret(c.AuthSecret.String)
		if e != nil {
			return c, e
		}
		c.AuthSecret.String = plain
	}
	if c.Env != "" {
		envJSON := c.Env
		if !strings.HasPrefix(strings.TrimSpace(envJSON), "{") {
			plain, e := decryptUpstreamSecret(envJSON)
			if e != nil {
				return c, fmt.Errorf("cannot decrypt upstream environment: %w", e)
			}
			envJSON = plain
		}
		var env map[string]string
		if e := json.Unmarshal([]byte(envJSON), &env); e != nil {
			return c, fmt.Errorf("invalid upstream environment JSON")
		}
		encoded, _ := json.Marshal(env)
		c.Env = string(encoded)
	}
	return c, nil
}
func (m *upstreamManager) enabledIDs(ctx context.Context) ([]string, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT id FROM upstream_servers WHERE enabled=1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
func (m *upstreamManager) connect(ctx context.Context, id string) (*upstreamEntry, error) {
	m.connectMu.Lock()
	defer m.connectMu.Unlock()
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			delays := []time.Duration{0, 500 * time.Millisecond, 1500 * time.Millisecond}
			delay := delays[attempt]
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		entry, err := m.connectOnce(ctx, id)
		if err == nil {
			return entry, nil
		}
		last = err
		if strings.Contains(strings.ToLower(err.Error()), "disabled") {
			m.status(context.Background(), id, "disabled", "")
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	m.status(context.Background(), id, "error", fmt.Sprint(last))
	return nil, last
}
func (m *upstreamManager) connectOnce(ctx context.Context, id string) (*upstreamEntry, error) {
	m.mu.Lock()
	if e := m.clients[id]; e != nil {
		m.mu.Unlock()
		return e, nil
	}
	m.mu.Unlock()
	c, err := m.loadConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	if !c.Enabled {
		return nil, fmt.Errorf("upstream server %q is disabled", id)
	}
	timeout := time.Duration(c.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	secret := ""
	if c.AuthSecret.Valid {
		secret = c.AuthSecret.String
	}
	var client upstreamClient
	if c.Transport == "stdio" {
		client, err = newStdioUpstream(c, timeout)
	} else if c.Transport == "streamable-http" {
		client, err = newHTTPUpstream(c, secret, timeout)
	} else {
		err = fmt.Errorf("unsupported upstream transport %q", c.Transport)
	}
	if err != nil {
		m.status(context.Background(), id, "error", err.Error())
		return nil, err
	}
	tools, err := client.List(ctx)
	if err != nil {
		_ = client.Close()
		m.status(context.Background(), id, "error", err.Error())
		return nil, err
	}
	e := &upstreamEntry{config: c, client: client, tools: tools}
	m.mu.Lock()
	if old := m.clients[id]; old != nil {
		_ = client.Close()
		e = old
	} else {
		m.clients[id] = e
	}
	m.mu.Unlock()
	if err = m.cacheTools(ctx, id, tools); err != nil {
		m.mu.Lock()
		delete(m.clients, id)
		m.mu.Unlock()
		_ = client.Close()
		return nil, err
	}
	m.status(context.Background(), id, "connected", "")
	return e, nil
}
func (m *upstreamManager) disabledIDs(ctx context.Context) ([]string, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT id FROM upstream_servers WHERE enabled=0 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
func (m *upstreamManager) status(ctx context.Context, id, state, message string) {
	_, _ = m.db.ExecContext(ctx, `UPDATE upstream_servers SET status=?,last_error=?,updated_at=? WHERE id=?`, state, nullIfEmpty(message), time.Now().UTC().Format(time.RFC3339Nano), id)
}
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	if len(s) > 500 {
		s = s[:500]
	}
	return s
}
func (m *upstreamManager) cacheTools(ctx context.Context, id string, tools []upstreamToolInfo) error {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM upstream_tools WHERE server_id=?`, id); err != nil {
		return err
	}
	for _, t := range tools {
		schema, _ := json.Marshal(t.InputSchema)
		annotations, _ := json.Marshal(t.Annotations)
		exposed := id + "__" + t.Name
		if _, err = tx.ExecContext(ctx, `INSERT INTO upstream_tools(server_id,name,exposed_name,description,input_schema,annotations,exposed,updated_at) VALUES(?,?,?,?,?,?,1,?)`, id, t.Name, exposed, t.Description, string(schema), string(annotations), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (m *upstreamManager) call(ctx context.Context, id, name string, args map[string]any) (upstreamResult, error) {
	current, configErr := m.loadConfig(ctx, id)
	if configErr != nil {
		m.mu.Lock()
		old := m.clients[id]
		delete(m.clients, id)
		m.mu.Unlock()
		if old != nil {
			_ = old.client.Close()
		}
		m.status(context.Background(), id, "error", configErr.Error())
		return upstreamResult{}, configErr
	}
	m.mu.Lock()
	existing := m.clients[id]
	changed := existing != nil && upstreamConfigChanged(existing.config, current)
	if changed {
		delete(m.clients, id)
	}
	m.mu.Unlock()
	if changed {
		_ = existing.client.Close()
	}
	e, err := m.connect(ctx, id)
	if err != nil {
		return upstreamResult{}, err
	}
	result, err := e.client.Call(ctx, name, args)
	if err == nil {
		return result, nil
	}
	if !isUpstreamDisconnect(err) {
		return result, err
	}
	m.mu.Lock()
	if m.clients[id] == e {
		delete(m.clients, id)
	}
	m.mu.Unlock()
	_ = e.client.Close()
	e, err = m.connect(ctx, id)
	if err != nil {
		return upstreamResult{}, err
	}
	return e.client.Call(ctx, name, args)
}
func isUpstreamDisconnect(err error) bool {
	s := strings.ToLower(err.Error())
	for _, v := range []string{"closed", "terminated", "not connected", "connection reset", "broken pipe", "eof", "aborted"} {
		if strings.Contains(s, v) {
			return true
		}
	}
	return false
}
func (m *upstreamManager) register(ctx context.Context, r *Registry) error {
	m.registerMu.Lock()
	defer m.registerMu.Unlock()
	if m.db == nil {
		return nil
	}
	ids, err := m.enabledIDs(ctx)
	if err != nil {
		return err
	}
	disabled, disabledErr := m.disabledIDs(ctx)
	if disabledErr == nil {
		for _, id := range disabled {
			m.status(ctx, id, "disabled", "")
		}
	}
	active := map[string]bool{}
	for _, id := range ids {
		active[id] = true
	}
	m.mu.Lock()
	disabledClients := []upstreamClient{}
	for id, e := range m.clients {
		if !active[id] {
			delete(m.clients, id)
			disabledClients = append(disabledClients, e.client)
		}
	}
	m.mu.Unlock()
	for _, client := range disabledClients {
		_ = client.Close()
	}
	r.removeUpstreamNotIn(active)
	for _, id := range ids {
		current, configErr := m.loadConfig(ctx, id)
		if configErr != nil {
			m.mu.Lock()
			old := m.clients[id]
			delete(m.clients, id)
			m.mu.Unlock()
			if old != nil {
				_ = old.client.Close()
			}
			r.removeUpstreamServerToolsExcept(id, map[string]bool{})
			m.status(context.Background(), id, "error", configErr.Error())
			continue
		}
		m.mu.Lock()
		existing := m.clients[id]
		changed := existing != nil && upstreamConfigChanged(existing.config, current)
		if changed {
			delete(m.clients, id)
		}
		m.mu.Unlock()
		if changed {
			_ = existing.client.Close()
		}
		e, err := m.connect(ctx, id)
		if err != nil {
			continue
		}
		keep := map[string]bool{}
		for _, tool := range e.tools {
			keep[tool.Name] = true
		}
		r.removeUpstreamServerToolsExcept(id, keep)
		for _, tool := range e.tools {
			if err := registerUpstreamTool(r, m, id, tool); err != nil {
				return err
			}
		}
	}
	return nil
}
func upstreamConfigChanged(a, b upstreamConfig) bool {
	return a.Name != b.Name || a.Transport != b.Transport || a.Command != b.Command || a.CWD != b.CWD || a.URL != b.URL || a.AuthType != b.AuthType || a.AuthSecret != b.AuthSecret || a.Args != b.Args || a.Env != b.Env || a.Headers != b.Headers || a.ReadRoots != b.ReadRoots || a.WriteRoots != b.WriteRoots || a.TimeoutMS != b.TimeoutMS || a.Enabled != b.Enabled
}
func registerUpstreamTool(r *Registry, m *upstreamManager, id string, t upstreamToolInfo) error {
	fields := map[string]ToolField{}
	props, _ := t.InputSchema["properties"].(map[string]any)
	required := map[string]bool{}
	if list, ok := t.InputSchema["required"].([]any); ok {
		for _, v := range list {
			if s, ok := v.(string); ok {
				required[s] = true
			}
		}
	}
	for name, raw := range props {
		p, _ := raw.(map[string]any)
		if p == nil {
			continue
		}
		typ, _ := p["type"].(string)
		if typ == "" {
			typ = "any"
		}
		switch typ {
		case "string", "number", "integer", "boolean", "array", "object", "null", "any":
		default:
			typ = "any"
		}
		f := ToolField{Type: typ, Required: required[name]}
		f.Description, _ = p["description"].(string)
		f.Pattern, _ = p["pattern"].(string)
		if n, ok := p["minLength"].(float64); ok {
			v := int(n)
			f.MinLength = &v
		}
		if n, ok := p["maxLength"].(float64); ok {
			v := int(n)
			f.MaxLength = &v
		}
		if n, ok := p["minimum"].(float64); ok {
			v := int(n)
			f.Minimum = &v
		}
		if n, ok := p["maximum"].(float64); ok {
			v := int(n)
			f.Maximum = &v
		}
		if en, ok := p["enum"].([]any); ok {
			for _, v := range en {
				if s, ok := v.(string); ok {
					f.Enum = append(f.Enum, s)
				}
			}
		}
		if typ == "array" {
			if item, ok := p["items"].(map[string]any); ok {
				f.ItemsType, _ = item["type"].(string)
				if n, ok := item["minLength"].(float64); ok {
					v := int(n)
					f.ItemsMinLength = &v
				}
				if n, ok := item["maxLength"].(float64); ok {
					v := int(n)
					f.ItemsMaxLength = &v
				}
			}
			if n, ok := p["minItems"].(float64); ok {
				v := int(n)
				f.MinItems = &v
			}
			if n, ok := p["maxItems"].(float64); ok {
				v := int(n)
				f.MaxItems = &v
			}
		}
		fields[name] = f
	}
	description := fmt.Sprintf("[%s] %s", id, t.Description)
	if t.Description == "" {
		description = fmt.Sprintf("[%s] %s", id, t.Name)
	}
	tool := newTool(id+"__"+t.Name, description, fields)
	tool.InputSchema = t.InputSchema
	risk := "medium"
	if t.Annotations["readOnlyHint"] == true {
		risk = "low"
	}
	tool.Risk = risk
	return r.Upsert(tool, func(ctx context.Context, args map[string]any) (any, error) {
		out, err := m.call(ctx, id, t.Name, args)
		if err != nil {
			return nil, err
		}
		if len(out.Content) > 0 {
			return map[string]any{"content": out.Content, "isError": out.IsError}, nil
		}
		if out.StructuredContent != nil {
			b, _ := json.Marshal(out.StructuredContent)
			return map[string]any{"content": []map[string]string{{"type": "text", "text": string(b)}}}, nil
		}
		return map[string]any{"content": []map[string]string{{"type": "text", "text": "{}"}}}, nil
	})
}

// EncryptSecret stores dashboard-managed browser and upstream secrets with the same
// AES-256-GCM envelope used by the TypeScript runtime.
func EncryptSecret(value string) (string, error) {
	key := os.Getenv("TOOLSMITH_ENCRYPTION_KEY")
	if key == "" {
		key = os.Getenv("TOOLSMITH_SUDO_ENCRYPTION_KEY")
	}
	if len(key) < 32 {
		return "", errors.New("TOOLSMITH_ENCRYPTION_KEY must contain at least 32 characters")
	}
	block, err := aes.NewCipher([]byte(key)[:32])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err = io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nil, nonce, []byte(value), nil)
	return base64.StdEncoding.EncodeToString(nonce) + "." + base64.StdEncoding.EncodeToString(sealed[len(sealed)-gcm.Overhead():]) + "." + base64.StdEncoding.EncodeToString(sealed[:len(sealed)-gcm.Overhead()]), nil
}

type UpstreamTestInput struct {
	Transport, Command, CWD, URL, AuthType, AuthSecret string
	Args, Env, Headers                                 string
	TimeoutMS                                          int
}

func TestUpstream(ctx context.Context, in UpstreamTestInput) ([]map[string]any, error) {
	timeout := time.Duration(in.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c := upstreamConfig{Transport: in.Transport, Command: sql.NullString{String: in.Command, Valid: in.Command != ""}, CWD: in.CWD, URL: in.URL, AuthType: in.AuthType, Args: in.Args, Env: in.Env, Headers: in.Headers, TimeoutMS: int(timeout / time.Millisecond), Enabled: true}
	var client upstreamClient
	var err error
	if in.Transport == "stdio" {
		client, err = newStdioUpstream(c, timeout)
	} else if in.Transport == "streamable-http" {
		client, err = newHTTPUpstream(c, in.AuthSecret, timeout)
	} else {
		return nil, fmt.Errorf("unsupported upstream transport %q", in.Transport)
	}
	if err != nil {
		return nil, err
	}
	defer client.Close()
	tools, err := client.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		out = append(out, map[string]any{"name": tool.Name, "description": tool.Description, "inputSchema": tool.InputSchema, "annotations": tool.Annotations})
	}
	return out, nil
}

func decryptUpstreamSecret(value string) (string, error) {
	key := os.Getenv("TOOLSMITH_ENCRYPTION_KEY")
	if key == "" {
		key = os.Getenv("TOOLSMITH_SUDO_ENCRYPTION_KEY")
	}
	if len(key) < 32 {
		return "", errors.New("TOOLSMITH_ENCRYPTION_KEY must contain at least 32 characters to use upstream secrets")
	}
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return "", errors.New("invalid encrypted upstream secret")
	}
	decode := func(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(s) }
	iv, e := decode(parts[0])
	if e != nil {
		return "", e
	}
	tag, e := decode(parts[1])
	if e != nil {
		return "", e
	}
	ciphertext, e := decode(parts[2])
	if e != nil {
		return "", e
	}
	block, e := aes.NewCipher([]byte(key)[:32])
	if e != nil {
		return "", e
	}
	gcm, e := cipher.NewGCM(block)
	if e != nil {
		return "", e
	}
	sealed := append(ciphertext, tag...)
	plain, e := gcm.Open(nil, iv, sealed, nil)
	return string(plain), e
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func decodeTools(raw json.RawMessage) ([]upstreamToolInfo, error) {
	var v struct {
		Tools []upstreamToolInfo `json:"tools"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return v.Tools, nil
}

type httpUpstream struct {
	url             string
	headers         http.Header
	client          *http.Client
	session         string
	protocolVersion string
	mu              sync.Mutex
	next            int
	timeout         time.Duration
}

func newHTTPUpstream(c upstreamConfig, secret string, timeout time.Duration) (*httpUpstream, error) {
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid upstream URL")
	}
	headers := http.Header{}
	rawHeaders := map[string]string{}
	_ = json.Unmarshal([]byte(c.Headers), &rawHeaders)
	for k, v := range rawHeaders {
		headers.Set(k, v)
	}
	for k := range headers {
		if strings.EqualFold(k, "authorization") || strings.EqualFold(k, "x-api-key") {
			headers.Del(k)
		}
	}
	if secret != "" {
		if c.AuthType == "bearer" {
			headers.Set("Authorization", "Bearer "+secret)
		} else if c.AuthType == "api-key" {
			headers.Set("x-api-key", secret)
		}
	}
	return &httpUpstream{url: c.URL, headers: headers, client: cli.NewHTTPClient(timeout, runtime.GOOS, os.Getenv("PREFIX")), timeout: timeout}, nil
}
func (h *httpUpstream) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.next++
	payload, _ := json.Marshal(rpcEnvelope{JSONRPC: "2.0", ID: h.next, Method: method, Params: params})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header = h.headers.Clone()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if h.session != "" {
		req.Header.Set("Mcp-Session-Id", h.session)
	}
	if h.protocolVersion != "" && method != "initialize" {
		req.Header.Set("MCP-Protocol-Version", h.protocolVersion)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("upstream HTTP %d: %s", resp.StatusCode, readLimited(resp.Body, 4096))
	}
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		h.session = sid
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		body = lastSSEData(body)
	}
	var envelope rpcEnvelope
	if err = json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	if envelope.Error != nil {
		return nil, fmt.Errorf("upstream RPC %d: %s", envelope.Error.Code, envelope.Error.Message)
	}
	return envelope.Result, nil
}
func (h *httpUpstream) notify(ctx context.Context, method string, params any) {
	payload, _ := json.Marshal(rpcEnvelope{JSONRPC: "2.0", Method: method, Params: params})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.url, bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header = h.headers.Clone()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if h.session != "" {
		req.Header.Set("Mcp-Session-Id", h.session)
	}
	if h.protocolVersion != "" {
		req.Header.Set("MCP-Protocol-Version", h.protocolVersion)
	}
	resp, err := h.client.Do(req)
	if err == nil {
		if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
			h.session = sid
		}
		_ = resp.Body.Close()
	}
}
func (h *httpUpstream) List(ctx context.Context) ([]upstreamToolInfo, error) {
	initResult, err := h.request(ctx, "initialize", map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "toolsmith-upstream", "version": "0.13.7-go"}})
	if err != nil {
		return nil, err
	}
	var negotiated struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(initResult, &negotiated)
	h.protocolVersion = negotiated.ProtocolVersion
	if h.protocolVersion == "" {
		h.protocolVersion = "2025-03-26"
	}
	h.notify(ctx, "notifications/initialized", map[string]any{})
	raw, err := h.request(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	return decodeTools(raw)
}
func (h *httpUpstream) Call(ctx context.Context, name string, args map[string]any) (upstreamResult, error) {
	raw, err := h.request(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return upstreamResult{}, err
	}
	var result upstreamResult
	err = json.Unmarshal(raw, &result)
	return result, err
}
func (h *httpUpstream) Close() error {
	if h.session != "" {
		req, _ := http.NewRequest(http.MethodDelete, h.url, nil)
		req.Header = h.headers.Clone()
		req.Header.Set("Mcp-Session-Id", h.session)
		if h.protocolVersion != "" {
			req.Header.Set("MCP-Protocol-Version", h.protocolVersion)
		}
		resp, err := h.client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
	}
	return nil
}
func lastSSEData(body []byte) []byte {
	var last []byte
	for _, line := range bytes.Split(body, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if bytes.HasPrefix(line, []byte("data:")) {
			last = bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		}
	}
	return last
}
func readLimited(r io.Reader, n int64) string {
	b, _ := io.ReadAll(io.LimitReader(r, n))
	return string(b)
}

type stdioUpstream struct {
	cmd       *exec.Cmd
	startedAt time.Time
	stdin     io.WriteCloser
	scanner   *bufio.Scanner
	mu        sync.Mutex
	next      int
	timeout   time.Duration
}

func resolveStdioCommand(command, cwd, envJSON string) (string, error) {
	if strings.TrimSpace(command) == "" || strings.ContainsRune(command, 0) {
		return "", fmt.Errorf("invalid stdio command")
	}
	candidate := command
	if !filepath.IsAbs(candidate) {
		if strings.Contains(candidate, string(filepath.Separator)) {
			base := cwd
			if base == "" {
				base = "."
			}
			candidate = filepath.Join(base, candidate)
		} else {
			dirs := []string{}
			var env map[string]string
			_ = json.Unmarshal([]byte(envJSON), &env)
			if env["PATH"] != "" {
				dirs = append(dirs, strings.Split(env["PATH"], string(os.PathListSeparator))...)
			}
			if path := os.Getenv("PATH"); path != "" {
				dirs = append(dirs, strings.Split(path, string(os.PathListSeparator))...)
			}
			home, _ := os.UserHomeDir()
			dirs = append(dirs, filepath.Join(home, ".local", "bin"), "/usr/local/bin", "/usr/bin", "/bin")
			fnmDirs, _ := filepath.Glob(filepath.Join(home, ".local", "share", "fnm", "node-versions", "*", "installation", "bin"))
			dirs = append(dirs, fnmDirs...)
			found := ""
			for _, dir := range dirs {
				if dir == "" {
					continue
				}
				test := filepath.Join(dir, candidate)
				resolvedTest, e := filepath.EvalSymlinks(test)
				if e != nil {
					continue
				}
				if info, e := os.Stat(resolvedTest); e == nil && info.Mode().IsRegular() && info.Mode()&0111 != 0 {
					found = resolvedTest
					break
				}
			}
			if found == "" {
				return "", fmt.Errorf("stdio command %q not found in configured command paths", command)
			}
			candidate = found
		}
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("stdio command %q not found: %w", command, err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
		return "", fmt.Errorf("stdio command %q is not an executable file", command)
	}
	return resolved, nil
}

func newStdioUpstream(c upstreamConfig, timeout time.Duration) (*stdioUpstream, error) {
	if !c.Command.Valid || c.Command.String == "" {
		return nil, fmt.Errorf("stdio upstream %q has no command", c.ID)
	}
	resolved, resolveErr := resolveStdioCommand(c.Command.String, c.CWD, c.Env)
	if resolveErr != nil {
		return nil, resolveErr
	}
	c.Command.String = resolved
	var args []string
	_ = json.Unmarshal([]byte(c.Args), &args)
	var env map[string]string
	_ = json.Unmarshal([]byte(c.Env), &env)
	for _, root := range decodeStrings(c.ReadRoots) {
		args = append(args, "--automation-read-root", root)
	}
	for _, root := range decodeStrings(c.WriteRoots) {
		args = append(args, "--automation-write-root", root)
	}
	cmd := exec.Command(c.Command.String, args...)
	cmd.Dir = c.CWD
	if cmd.Dir == "" {
		cmd.Dir = "."
	}
	safeEnv := map[string]string{}
	for _, key := range []string{"HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "TEMP", "TMP", "LANG", "LC_ALL", "TERM", "COLORTERM", "DISPLAY", "WAYLAND_DISPLAY", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "DBUS_SESSION_BUS_ADDRESS", "SSH_AUTH_SOCK", "GPG_AGENT_INFO", "NO_COLOR", "CI"} {
		if value := os.Getenv(key); value != "" {
			safeEnv[key] = value
		}
	}
	paths := []string{}
	if env["PATH"] != "" {
		paths = append(paths, strings.Split(env["PATH"], string(os.PathListSeparator))...)
	}
	if path := os.Getenv("PATH"); path != "" {
		paths = append(paths, strings.Split(path, string(os.PathListSeparator))...)
	}
	home, _ := os.UserHomeDir()
	paths = append(paths, filepath.Join(home, ".local", "bin"), "/usr/local/bin", "/usr/bin", "/bin")
	fnmDirs, _ := filepath.Glob(filepath.Join(home, ".local", "share", "fnm", "node-versions", "*", "installation", "bin"))
	paths = append(paths, fnmDirs...)
	seen := map[string]bool{}
	unique := []string{}
	for _, p := range paths {
		if p != "" && !seen[p] {
			seen[p] = true
			unique = append(unique, p)
		}
	}
	safeEnv["PATH"] = strings.Join(unique, string(os.PathListSeparator))
	for k, v := range env {
		safeEnv[k] = v
	}
	cmd.Env = make([]string, 0, len(safeEnv))
	for k, v := range safeEnv {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4096), 8<<20)
	return &stdioUpstream{cmd: cmd, startedAt: time.Now().UTC(), stdin: stdin, scanner: scanner, timeout: timeout}, nil
}
func decodeStrings(raw string) []string {
	var out []string
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}
func (s *stdioUpstream) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	id := s.next
	payload, _ := json.Marshal(rpcEnvelope{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if _, err := s.stdin.Write(append(payload, '\n')); err != nil {
		return nil, err
	}
	type answer struct {
		raw json.RawMessage
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		for s.scanner.Scan() {
			line := append([]byte(nil), s.scanner.Bytes()...)
			var env rpcEnvelope
			if json.Unmarshal(line, &env) != nil || env.ID != id {
				continue
			}
			if env.Error != nil {
				ch <- answer{err: fmt.Errorf("upstream RPC %d: %s", env.Error.Code, env.Error.Message)}
				return
			}
			ch <- answer{raw: env.Result}
			return
		}
		if err := s.scanner.Err(); err != nil {
			ch <- answer{err: err}
		} else {
			ch <- answer{err: io.EOF}
		}
	}()
	select {
	case a := <-ch:
		return a.raw, a.err
	case <-ctx.Done():
		if s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		return nil, ctx.Err()
	}
}
func (s *stdioUpstream) notify(method string, params any) {
	payload, _ := json.Marshal(rpcEnvelope{JSONRPC: "2.0", Method: method, Params: params})
	_, _ = s.stdin.Write(append(payload, '\n'))
}
func (s *stdioUpstream) List(ctx context.Context) ([]upstreamToolInfo, error) {
	_, err := s.request(ctx, "initialize", map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "toolsmith-upstream", "version": "0.13.7-go"}})
	if err != nil {
		return nil, err
	}
	s.notify("notifications/initialized", map[string]any{})
	raw, err := s.request(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	return decodeTools(raw)
}
func (s *stdioUpstream) Call(ctx context.Context, name string, args map[string]any) (upstreamResult, error) {
	raw, err := s.request(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return upstreamResult{}, err
	}
	var result upstreamResult
	err = json.Unmarshal(raw, &result)
	return result, err
}
func (s *stdioUpstream) Close() error {
	_ = s.stdin.Close()
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	return s.cmd.Wait()
}

// UpstreamLifecycle owns upstream child processes and HTTP sessions.
type UpstreamLifecycle struct{ manager *upstreamManager }

func NewUpstreamManager(db *sql.DB) *UpstreamLifecycle {
	if db == nil {
		return nil
	}
	return &UpstreamLifecycle{manager: newUpstreamManager(db)}
}
func (u *UpstreamLifecycle) Close() {
	if u != nil && u.manager != nil {
		u.manager.close()
	}
}

// ProcessSnapshots exposes active stdio upstream children to the dashboard's managed process inventory.
func (u *UpstreamLifecycle) ProcessSnapshots() []map[string]any {
	if u == nil || u.manager == nil {
		return nil
	}
	m := u.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []map[string]any{}
	for id, entry := range m.clients {
		child, ok := entry.client.(*stdioUpstream)
		if !ok || child.cmd == nil || child.cmd.Process == nil {
			continue
		}
		out = append(out, map[string]any{"id": "upstream:" + id, "pid": child.cmd.Process.Pid, "source": "upstream", "kind": "service", "label": entry.config.Name, "status": "running", "startedAt": child.startedAt.Format(time.RFC3339Nano), "stoppable": true})
	}
	return out
}

// StopProcess closes one active upstream child and removes it from the connection cache.
func (u *UpstreamLifecycle) StopProcess(id string) bool {
	if u == nil || u.manager == nil {
		return false
	}
	m := u.manager
	m.mu.Lock()
	entry := m.clients[id]
	if entry != nil {
		delete(m.clients, id)
	}
	m.mu.Unlock()
	if entry == nil {
		return false
	}
	_ = entry.client.Close()
	if m.db != nil {
		m.status(context.Background(), id, "stopped", "")
	}
	return true
}
