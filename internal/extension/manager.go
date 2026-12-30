package extension

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"
)

const connectTimeout = 30 * time.Second

// ErrExists is returned when installing an extension with a duplicate name.
var ErrExists = errors.New("extension: already exists")

type clientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Options configures a Manager.
type Options struct {
	Store    Store
	Logger   *slog.Logger
	Version  string
	OnChange func()
	Now      func() time.Time
}

type entry struct {
	name string
	opMu sync.Mutex
	mu   sync.RWMutex

	spec       Spec
	conn       rpcConn
	discovered []mcpTool
	status     string
	lastError  string
	createdAt  time.Time
	updatedAt  time.Time
}

// Manager owns extension definitions, connections and the exposed tool set.
type Manager struct {
	store     Store
	log       *slog.Logger
	info      clientInfo
	now       func() time.Time
	onChange  func()
	mu        sync.RWMutex
	entries   map[string]*entry
	closed    bool
	cancel    context.CancelFunc
	startOnce sync.Once
	closeOnce sync.Once
	wg        sync.WaitGroup
}

// NewManager loads persisted extensions from Store. Connections are opened
// lazily by Start or by Enable/Reload.
func NewManager(ctx context.Context, opts Options) (*Manager, error) {
	if opts.Store == nil {
		return nil, errors.New("extension: store is required")
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	version := opts.Version
	if version == "" {
		version = "dev"
	}
	m := &Manager{
		store:    opts.Store,
		log:      log,
		info:     clientInfo{Name: "peanuts", Version: version},
		now:      nowFn,
		onChange: opts.OnChange,
		entries:  map[string]*entry{},
	}
	records, err := opts.Store.ListExtensions(ctx)
	if err != nil {
		return nil, fmt.Errorf("加载扩展失败: %w", err)
	}
	for _, rec := range records {
		spec := copySpec(rec.Spec)
		if spec.Name == "" {
			spec.Name = rec.Name
		}
		spec.Name = rec.Name
		if err := normalizeSpec(&spec); err != nil {
			return nil, fmt.Errorf("扩展 %s 配置无效: %w", rec.Name, err)
		}
		status := StatusDisabled
		if spec.Enabled {
			status = StatusStopped
		}
		createdAt := rec.CreatedAt
		updatedAt := rec.UpdatedAt
		if createdAt.IsZero() {
			createdAt = nowFn().UTC()
		}
		if updatedAt.IsZero() {
			updatedAt = createdAt
		}
		m.entries[rec.Name] = &entry{
			name:      rec.Name,
			spec:      spec,
			status:    status,
			createdAt: createdAt,
			updatedAt: updatedAt,
		}
	}
	return m, nil
}

func (m *Manager) snapshotEntries() []*entry {
	m.mu.RLock()
	out := make([]*entry, 0, len(m.entries))
	for _, e := range m.entries {
		out = append(out, e)
	}
	m.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func (m *Manager) lookupEntry(name string) (*entry, error) {
	m.mu.RLock()
	closed := m.closed
	e := m.entries[name]
	m.mu.RUnlock()
	if closed {
		return nil, errors.New("扩展管理器已关闭")
	}
	if e == nil {
		return nil, ErrNotFound
	}
	return e, nil
}

func (m *Manager) notifyChanged() {
	if m.onChange != nil {
		m.onChange()
	}
}

func (e *entry) snapshotSpec() Spec {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return copySpec(e.spec)
}

func (e *entry) record(spec Spec, updatedAt time.Time) Record {
	e.mu.RLock()
	createdAt := e.createdAt
	e.mu.RUnlock()
	return Record{Name: e.name, Spec: copySpec(spec), CreatedAt: createdAt, UpdatedAt: updatedAt}
}

func (e *entry) activeToolsLocked() []ToolSpec {
	if !e.spec.Enabled || e.conn == nil || e.status != StatusReady {
		return nil
	}
	out := make([]ToolSpec, 0, len(e.discovered))
	for _, t := range e.discovered {
		ov, configured := e.spec.ToolConfig[t.Name]
		if !configured {
			ov = ToolOverride{}
		}
		tier, scopes, enabled := effectiveOverride(ov)
		if !enabled {
			continue
		}
		out = append(out, ToolSpec{
			Extension:   e.spec.Name,
			Name:        t.Qualified,
			Tool:        t.Name,
			Description: t.Description,
			InputSchema: append(json.RawMessage(nil), t.InputSchema...),
			MinTier:     tier,
			Scopes:      scopes,
		})
	}
	return out
}

func (m *Manager) entryInfo(e *entry) Info {
	e.mu.RLock()
	spec := copySpec(e.spec)
	conn := e.conn
	discovered := append([]mcpTool(nil), e.discovered...)
	status := e.status
	lastErr := e.lastError
	createdAt := e.createdAt
	updatedAt := e.updatedAt
	e.mu.RUnlock()

	switch {
	case !spec.Enabled:
		status = StatusDisabled
	case conn == nil && status != StatusError && status != StatusConnecting:
		status = StatusStopped
	}
	doc, hasSchema, _ := parseConfigSchema(spec.ConfigSchema)
	env := maskEnv(spec.Env)
	var cfg map[string]any
	if hasSchema {
		cfg = maskConfig(doc, spec.Config)
	}
	if cfg == nil && len(spec.Config) > 0 {
		cfg = copyAnyMap(spec.Config)
	}
	tools := make([]ToolInfo, 0, len(discovered))
	for _, t := range discovered {
		ov, configured := spec.ToolConfig[t.Name]
		if !configured {
			ov = ToolOverride{}
		}
		tier, scopes, enabled := effectiveOverride(ov)
		tools = append(tools, ToolInfo{
			Name:        t.Qualified,
			Tool:        t.Name,
			Description: t.Description,
			InputSchema: append(json.RawMessage(nil), t.InputSchema...),
			MinTier:     tier.String(),
			Scopes:      scopes,
			Enabled:     enabled,
			Configured:  configured,
		})
	}
	sortToolInfos(tools)
	return Info{
		Name:         spec.Name,
		Description:  spec.Description,
		Transport:    spec.Transport,
		Command:      spec.Command,
		Args:         append([]string(nil), spec.Args...),
		Env:          env,
		URL:          spec.URL,
		ConfigSchema: spec.ConfigSchema,
		Config:       cfg,
		Enabled:      spec.Enabled,
		Status:       status,
		LastError:    lastErr,
		Tools:        tools,
		CreatedAt:    createdAt,
		UpdatedAt:    updatedAt,
	}
}

func dial(ctx context.Context, spec Spec, meta clientInfo, log *slog.Logger) (rpcConn, []mcpTool, error) {
	expanded := expandSpec(spec)
	var conn rpcConn
	switch spec.Transport {
	case TransportStdio:
		c, err := startStdio(expanded.Command, expanded.Args, expanded.Env, log)
		if err != nil {
			return nil, nil, err
		}
		conn = c
	case TransportHTTP:
		conn = newHTTPConn(expanded.URL)
	default:
		return nil, nil, fmt.Errorf("不支持的传输方式 %q", spec.Transport)
	}
	ok := false
	defer func() {
		if !ok {
			_ = conn.Close()
		}
	}()
	var init initResult
	params := map[string]any{
		"protocolVersion": mcpProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      meta,
	}
	if err := conn.Call(ctx, "initialize", params, &init); err != nil {
		return nil, nil, fmt.Errorf("初始化失败: %w", err)
	}
	if setter, ok := conn.(interface{ setProtocolVersion(string) }); ok && init.ProtocolVersion != "" {
		setter.setProtocolVersion(init.ProtocolVersion)
	}
	if err := conn.Notify(ctx, "notifications/initialized", nil); err != nil {
		return nil, nil, fmt.Errorf("初始化确认失败: %w", err)
	}
	tools, err := listAllTools(ctx, conn)
	if err != nil {
		return nil, nil, err
	}
	tools = assignQualifiedNames(spec.Name, tools)
	ok = true
	return conn, tools, nil
}

// connectLocked dials the extension and installs the new connection. The
// caller must hold e.opMu and invoke notifyChanged after releasing it.
func (m *Manager) connectLocked(e *entry, parent context.Context) error {
	spec := e.snapshotSpec()
	e.mu.Lock()
	old := e.conn
	e.conn = nil
	e.status = StatusConnecting
	e.lastError = ""
	e.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	ctx, cancel := context.WithTimeout(parent, connectTimeout)
	defer cancel()
	conn, tools, err := dial(ctx, spec, m.info, m.log)
	if err != nil {
		e.mu.Lock()
		e.status = StatusError
		e.lastError = truncateRunes(err.Error(), 500)
		e.mu.Unlock()
		return err
	}
	e.mu.Lock()
	e.conn = conn
	e.discovered = tools
	e.status = StatusReady
	e.lastError = ""
	e.mu.Unlock()
	return nil
}

func (m *Manager) closeEntryConn(e *entry) {
	e.mu.Lock()
	old := e.conn
	e.conn = nil
	e.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
}

// List returns every extension with masked secrets and current status.
func (m *Manager) List(ctx context.Context) ([]Info, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries := m.snapshotEntries()
	out := make([]Info, 0, len(entries))
	for _, e := range entries {
		out = append(out, m.entryInfo(e))
	}
	return out, nil
}

// Get returns one extension snapshot.
func (m *Manager) Get(ctx context.Context, name string) (Info, error) {
	if err := ctx.Err(); err != nil {
		return Info{}, err
	}
	e, err := m.lookupEntry(name)
	if err != nil {
		return Info{}, err
	}
	return m.entryInfo(e), nil
}

// Tools returns the active tools across all ready, enabled extensions.
func (m *Manager) Tools(ctx context.Context) ([]ToolSpec, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries := m.snapshotEntries()
	var out []ToolSpec
	for _, e := range entries {
		e.mu.RLock()
		out = append(out, e.activeToolsLocked()...)
		e.mu.RUnlock()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Install persists a new extension and connects it when enabled.
func (m *Manager) Install(ctx context.Context, in SpecInput) (Info, error) {
	spec := Spec{
		Name:         in.Name,
		Description:  in.Description,
		Transport:    in.Transport,
		Command:      in.Command,
		Args:         append([]string(nil), in.Args...),
		Env:          copyStringMap(in.Env),
		URL:          in.URL,
		ConfigSchema: in.ConfigSchema,
		Config:       copyAnyMap(in.Config),
		Enabled:      in.Enabled != nil && *in.Enabled,
	}
	if err := normalizeSpec(&spec); err != nil {
		return Info{}, err
	}
	now := m.now().UTC()
	e := &entry{
		name:      spec.Name,
		spec:      spec,
		status:    StatusDisabled,
		createdAt: now,
		updatedAt: now,
	}
	if spec.Enabled {
		e.status = StatusStopped
	}
	e.opMu.Lock()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		e.opMu.Unlock()
		return Info{}, errors.New("扩展管理器已关闭")
	}
	if _, exists := m.entries[spec.Name]; exists {
		m.mu.Unlock()
		e.opMu.Unlock()
		return Info{}, ErrExists
	}
	m.entries[spec.Name] = e
	m.mu.Unlock()
	rec := Record{Name: spec.Name, Spec: copySpec(spec), CreatedAt: now, UpdatedAt: now}
	if err := m.store.SaveExtension(ctx, rec); err != nil {
		m.mu.Lock()
		delete(m.entries, spec.Name)
		m.mu.Unlock()
		e.opMu.Unlock()
		return Info{}, err
	}
	if spec.Enabled {
		_ = m.connectLocked(e, ctx)
	}
	info := m.entryInfo(e)
	e.opMu.Unlock()
	m.notifyChanged()
	return info, nil
}

// Update modifies an existing extension, preserving secrets when masked values
// are submitted unchanged.
func (m *Manager) Update(ctx context.Context, name string, in SpecInput) (Info, error) {
	e, err := m.lookupEntry(name)
	if err != nil {
		return Info{}, err
	}
	e.opMu.Lock()
	old := e.snapshotSpec()
	spec := Spec{
		Name:         name,
		Description:  in.Description,
		Transport:    in.Transport,
		Command:      in.Command,
		Args:         append([]string(nil), in.Args...),
		Env:          mergeMaskedEnv(old.Env, in.Env),
		URL:          in.URL,
		ConfigSchema: in.ConfigSchema,
		Enabled:      old.Enabled,
		ToolConfig:   copySpec(old).ToolConfig,
	}
	if in.Enabled != nil {
		spec.Enabled = *in.Enabled
	}
	newDoc, newHasSchema, err := parseConfigSchema(spec.ConfigSchema)
	if err != nil {
		e.opMu.Unlock()
		return Info{}, err
	}
	spec.Config = mergeMaskedConfig(newDoc, newHasSchema, old.Config, in.Config)
	if err := normalizeSpec(&spec); err != nil {
		e.opMu.Unlock()
		return Info{}, err
	}
	now := m.now().UTC()
	rec := e.record(spec, now)
	rec.Name = name
	rec.Spec = copySpec(spec)
	rec.UpdatedAt = now
	if err := m.store.SaveExtension(ctx, rec); err != nil {
		e.opMu.Unlock()
		return Info{}, err
	}
	e.mu.Lock()
	e.spec = spec
	e.updatedAt = now
	if !spec.Enabled {
		oldConn := e.conn
		e.conn = nil
		e.status = StatusDisabled
		e.lastError = ""
		e.mu.Unlock()
		if oldConn != nil {
			_ = oldConn.Close()
		}
	} else {
		e.mu.Unlock()
		_ = m.connectLocked(e, ctx)
	}
	info := m.entryInfo(e)
	e.opMu.Unlock()
	m.notifyChanged()
	return info, nil
}

// Uninstall closes the connection and deletes the persisted extension.
func (m *Manager) Uninstall(ctx context.Context, name string) error {
	e, err := m.lookupEntry(name)
	if err != nil {
		return err
	}
	e.opMu.Lock()
	if err := m.store.DeleteExtension(ctx, name); err != nil {
		if errors.Is(err, ErrNotFound) {
			// Already gone from storage; still remove from memory.
		} else {
			e.opMu.Unlock()
			return err
		}
	}
	m.mu.Lock()
	delete(m.entries, name)
	m.mu.Unlock()
	e.mu.Lock()
	old := e.conn
	e.conn = nil
	e.discovered = nil
	e.status = StatusDisabled
	e.lastError = ""
	e.mu.Unlock()
	e.opMu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	m.notifyChanged()
	return nil
}

// Enable persists enabled=true and connects. A connection failure keeps the
// extension enabled with status=error and is returned to the caller.
func (m *Manager) Enable(ctx context.Context, name string) error {
	e, err := m.lookupEntry(name)
	if err != nil {
		return err
	}
	e.opMu.Lock()
	spec := e.snapshotSpec()
	if !spec.Enabled {
		spec.Enabled = true
		now := m.now().UTC()
		rec := e.record(spec, now)
		rec.Spec = copySpec(spec)
		rec.UpdatedAt = now
		if err := m.store.SaveExtension(ctx, rec); err != nil {
			e.opMu.Unlock()
			return err
		}
		e.mu.Lock()
		e.spec.Enabled = true
		e.updatedAt = now
		e.mu.Unlock()
	}
	e.mu.RLock()
	ready := e.conn != nil && e.status == StatusReady
	e.mu.RUnlock()
	var connErr error
	if !ready {
		connErr = m.connectLocked(e, ctx)
	}
	e.opMu.Unlock()
	m.notifyChanged()
	return connErr
}

// Disable persists enabled=false and closes the connection.
func (m *Manager) Disable(ctx context.Context, name string) error {
	e, err := m.lookupEntry(name)
	if err != nil {
		return err
	}
	e.opMu.Lock()
	spec := e.snapshotSpec()
	if spec.Enabled {
		spec.Enabled = false
		now := m.now().UTC()
		rec := e.record(spec, now)
		rec.Spec = copySpec(spec)
		rec.UpdatedAt = now
		if err := m.store.SaveExtension(ctx, rec); err != nil {
			e.opMu.Unlock()
			return err
		}
		e.mu.Lock()
		e.spec.Enabled = false
		e.updatedAt = now
		old := e.conn
		e.conn = nil
		e.status = StatusDisabled
		e.lastError = ""
		e.mu.Unlock()
		if old != nil {
			_ = old.Close()
		}
	} else {
		e.mu.Lock()
		e.status = StatusDisabled
		e.lastError = ""
		e.mu.Unlock()
	}
	e.opMu.Unlock()
	m.notifyChanged()
	return nil
}

// Reload closes the current connection and reconnects an enabled extension.
func (m *Manager) Reload(ctx context.Context, name string) error {
	e, err := m.lookupEntry(name)
	if err != nil {
		return err
	}
	e.opMu.Lock()
	spec := e.snapshotSpec()
	if !spec.Enabled {
		e.opMu.Unlock()
		return invalidf("扩展 %s 未启用，无法重载", name)
	}
	connErr := m.connectLocked(e, ctx)
	e.opMu.Unlock()
	m.notifyChanged()
	return connErr
}

// UpdateTool changes the tier/scopes/enabled policy of one discovered tool.
func (m *Manager) UpdateTool(ctx context.Context, qualified string, patch ToolPatch) (Info, error) {
	var newTier string
	if patch.MinTier != nil {
		t, err := ParseTier(*patch.MinTier)
		if err != nil {
			return Info{}, err
		}
		newTier = t.String()
	}
	var newScopes []string
	if patch.Scopes != nil {
		scopes, err := normalizeScopes(*patch.Scopes)
		if err != nil {
			return Info{}, err
		}
		newScopes = scopes
	}
	entries := m.snapshotEntries()
	for _, e := range entries {
		e.opMu.Lock()
		e.mu.RLock()
		qualifiedFound := false
		var toolName string
		for _, t := range e.discovered {
			if t.Qualified == qualified {
				toolName = t.Name
				qualifiedFound = true
				break
			}
		}
		e.mu.RUnlock()
		if !qualifiedFound {
			e.opMu.Unlock()
			continue
		}
		spec := e.snapshotSpec()
		ov, configured := spec.ToolConfig[toolName]
		if !configured {
			ov = ToolOverride{}
		}
		if patch.MinTier != nil {
			ov.MinTier = newTier
		}
		if patch.Scopes != nil {
			ov.Scopes = append([]string(nil), newScopes...)
		}
		if patch.Enabled != nil {
			ov.Disabled = !*patch.Enabled
		}
		if spec.ToolConfig == nil {
			spec.ToolConfig = map[string]ToolOverride{}
		}
		spec.ToolConfig[toolName] = ov
		if err := normalizeSpec(&spec); err != nil {
			e.opMu.Unlock()
			return Info{}, err
		}
		now := m.now().UTC()
		rec := e.record(spec, now)
		rec.Name = e.name
		rec.Spec = copySpec(spec)
		rec.UpdatedAt = now
		if err := m.store.SaveExtension(ctx, rec); err != nil {
			e.opMu.Unlock()
			return Info{}, err
		}
		e.mu.Lock()
		e.spec = spec
		e.updatedAt = now
		e.mu.Unlock()
		info := m.entryInfo(e)
		e.opMu.Unlock()
		m.notifyChanged()
		return info, nil
	}
	return Info{}, ErrToolNotFound
}

// CallTool invokes a tool on its owning extension connection.
func (m *Manager) CallTool(ctx context.Context, qualified string, args json.RawMessage) (string, bool, error) {
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 {
		trimmed = json.RawMessage(`{}`)
	}
	var argObj map[string]any
	if err := json.Unmarshal(trimmed, &argObj); err != nil || argObj == nil {
		if err == nil {
			return "", false, invalidf("工具参数必须是 JSON 对象")
		}
		return "", false, invalidf("工具参数不是合法的 JSON 对象")
	}
	entries := m.snapshotEntries()
	for _, e := range entries {
		e.mu.RLock()
		conn := e.conn
		ready := e.spec.Enabled && e.status == StatusReady
		toolName := ""
		disabled := false
		for _, t := range e.discovered {
			if t.Qualified != qualified {
				continue
			}
			if ov, ok := e.spec.ToolConfig[t.Name]; ok && ov.Disabled {
				disabled = true
				break
			}
			toolName = t.Name
			break
		}
		e.mu.RUnlock()
		if disabled || toolName == "" || conn == nil || !ready {
			continue
		}
		var res toolCallResult
		params := map[string]any{"name": toolName, "arguments": argObj}
		if err := conn.Call(ctx, "tools/call", params, &res); err != nil {
			return "", false, fmt.Errorf("扩展 %s 调用失败: %w", e.name, err)
		}
		text, isErr := formatToolResult(res)
		return text, isErr, nil
	}
	return "", false, ErrToolNotFound
}

// Start launches background connections for enabled extensions and derives
// the lifetime context canceled by Close.
func (m *Manager) Start(ctx context.Context) {
	m.startOnce.Do(func() {
		runCtx, cancel := context.WithCancel(ctx)
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			cancel()
			return
		}
		m.cancel = cancel
		m.mu.Unlock()
		for _, e := range m.snapshotEntries() {
			e.mu.RLock()
			enabled := e.spec.Enabled
			ready := e.conn != nil && e.status == StatusReady
			e.mu.RUnlock()
			if !enabled || ready {
				continue
			}
			m.wg.Add(1)
			go func(e *entry) {
				defer m.wg.Done()
				if runCtx.Err() != nil {
					return
				}
				e.opMu.Lock()
				if runCtx.Err() != nil {
					e.opMu.Unlock()
					return
				}
				e.mu.RLock()
				stillEnabled := e.spec.Enabled
				alreadyReady := e.conn != nil && e.status == StatusReady
				e.mu.RUnlock()
				var err error
				if stillEnabled && !alreadyReady {
					err = m.connectLocked(e, runCtx)
				}
				e.opMu.Unlock()
				if err != nil {
					m.log.Warn("extension start failed", "extension", e.name, "err", err)
				}
				if stillEnabled {
					m.notifyChanged()
				}
			}(e)
		}
	})
}

// Close cancels pending connects, closes every connection and waits for
// background work. Safe to call multiple times.
func (m *Manager) Close() error {
	m.closeOnce.Do(func() {
		m.mu.Lock()
		m.closed = true
		cancel := m.cancel
		m.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		m.wg.Wait()
		for _, e := range m.snapshotEntries() {
			e.opMu.Lock()
			m.closeEntryConn(e)
			e.opMu.Unlock()
		}
	})
	return nil
}
