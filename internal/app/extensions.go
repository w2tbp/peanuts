package app

import (
	"context"
	"errors"
	"strings"

	"peanuts/internal/extension"
	"peanuts/internal/server"
	"peanuts/internal/tool"
)

var _ server.ExtensionAdmin = (*App)(nil)

func mapExtensionError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, extension.ErrNotFound):
		return server.NewNotFound("扩展不存在")
	case errors.Is(err, extension.ErrToolNotFound):
		return server.NewNotFound("扩展工具不存在或未启用")
	case errors.Is(err, extension.ErrExists):
		return server.NewConflict("扩展名称已存在")
	case extension.IsInvalid(err):
		return server.NewBadRequest(err.Error())
	default:
		return err
	}
}

func mapExtensionConnectError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, extension.ErrNotFound) || extension.IsInvalid(err) {
		return mapExtensionError(err)
	}
	return server.NewConflict("扩展连接失败：" + err.Error())
}

func extensionView(info extension.Info) server.ExtensionView {
	tools := make([]server.ExtensionToolView, 0, len(info.Tools))
	for _, t := range info.Tools {
		scopes := t.Scopes
		if scopes == nil {
			scopes = []string{"both"}
		}
		tools = append(tools, server.ExtensionToolView{
			Name:           t.Name,
			Tool:           t.Tool,
			Description:    t.Description,
			InputSchema:    t.InputSchema,
			MinTier:        t.MinTier,
			Scopes:         scopes,
			Enabled:        t.Enabled,
			Configured:     t.Configured,
			DefaultMinTier: "owner",
			DefaultScopes:  []string{"both"},
		})
	}
	return server.ExtensionView{
		Name:         info.Name,
		Description:  info.Description,
		Transport:    info.Transport,
		Command:      info.Command,
		Args:         info.Args,
		Env:          info.Env,
		URL:          info.URL,
		ConfigSchema: info.ConfigSchema,
		Config:       info.Config,
		Enabled:      info.Enabled,
		Status:       info.Status,
		LastError:    info.LastError,
		Tools:        tools,
		CreatedAt:    info.CreatedAt,
		UpdatedAt:    info.UpdatedAt,
	}
}

func extensionSpecInput(name string, req server.ExtensionRequest) extension.SpecInput {
	if name == "" {
		name = strings.TrimSpace(req.Name)
	}
	return extension.SpecInput{
		Name:         name,
		Description:  req.Description,
		Transport:    req.Transport,
		Command:      req.Command,
		Args:         req.Args,
		Env:          req.Env,
		URL:          req.URL,
		ConfigSchema: req.ConfigSchema,
		Config:       req.Config,
		Enabled:      req.Enabled,
	}
}

// Extensions implements server.ExtensionAdmin.
func (a *App) Extensions(ctx context.Context) ([]server.ExtensionView, error) {
	if a.extMgr == nil {
		return nil, server.NewConflict("扩展管理器未初始化")
	}
	list, err := a.extMgr.List(ctx)
	if err != nil {
		return nil, mapExtensionError(err)
	}
	out := make([]server.ExtensionView, 0, len(list))
	for _, info := range list {
		out = append(out, extensionView(info))
	}
	return out, nil
}

func (a *App) InstallExtension(ctx context.Context, req server.ExtensionRequest) (server.ExtensionView, error) {
	if a.extMgr == nil {
		return server.ExtensionView{}, server.NewConflict("扩展管理器未初始化")
	}
	info, err := a.extMgr.Install(ctx, extensionSpecInput("", req))
	if err != nil {
		return server.ExtensionView{}, mapExtensionError(err)
	}
	return extensionView(info), nil
}

func (a *App) UpdateExtension(ctx context.Context, name string, req server.ExtensionRequest) (server.ExtensionView, error) {
	if a.extMgr == nil {
		return server.ExtensionView{}, server.NewConflict("扩展管理器未初始化")
	}
	if strings.TrimSpace(req.Name) != "" && strings.TrimSpace(req.Name) != name {
		return server.ExtensionView{}, server.NewBadRequest("扩展名称不可修改")
	}
	info, err := a.extMgr.Update(ctx, name, extensionSpecInput(name, req))
	if err != nil {
		return server.ExtensionView{}, mapExtensionError(err)
	}
	return extensionView(info), nil
}

func (a *App) UninstallExtension(ctx context.Context, name string) error {
	if a.extMgr == nil {
		return server.NewConflict("扩展管理器未初始化")
	}
	return mapExtensionError(a.extMgr.Uninstall(ctx, name))
}

func (a *App) EnableExtension(ctx context.Context, name string) (server.ExtensionView, error) {
	if a.extMgr == nil {
		return server.ExtensionView{}, server.NewConflict("扩展管理器未初始化")
	}
	if err := a.extMgr.Enable(ctx, name); err != nil {
		return server.ExtensionView{}, mapExtensionConnectError(err)
	}
	info, err := a.extMgr.Get(ctx, name)
	if err != nil {
		return server.ExtensionView{}, mapExtensionError(err)
	}
	return extensionView(info), nil
}

func (a *App) DisableExtension(ctx context.Context, name string) (server.ExtensionView, error) {
	if a.extMgr == nil {
		return server.ExtensionView{}, server.NewConflict("扩展管理器未初始化")
	}
	if err := a.extMgr.Disable(ctx, name); err != nil {
		return server.ExtensionView{}, mapExtensionError(err)
	}
	info, err := a.extMgr.Get(ctx, name)
	if err != nil {
		return server.ExtensionView{}, mapExtensionError(err)
	}
	return extensionView(info), nil
}

func (a *App) ReloadExtension(ctx context.Context, name string) (server.ExtensionView, error) {
	if a.extMgr == nil {
		return server.ExtensionView{}, server.NewConflict("扩展管理器未初始化")
	}
	if err := a.extMgr.Reload(ctx, name); err != nil {
		return server.ExtensionView{}, mapExtensionConnectError(err)
	}
	info, err := a.extMgr.Get(ctx, name)
	if err != nil {
		return server.ExtensionView{}, mapExtensionError(err)
	}
	return extensionView(info), nil
}

func (a *App) UpdateExtensionTool(ctx context.Context, name string, patch server.ExtensionToolPatch) (server.ExtensionView, error) {
	if a.extMgr == nil {
		return server.ExtensionView{}, server.NewConflict("扩展管理器未初始化")
	}
	info, err := a.extMgr.UpdateTool(ctx, name, extension.ToolPatch{
		MinTier: patch.MinTier,
		Scopes:  patch.Scopes,
		Enabled: patch.Enabled,
	})
	if err != nil {
		return server.ExtensionView{}, mapExtensionError(err)
	}
	return extensionView(info), nil
}

// onExtensionsChanged keeps the tool registry in sync with active extensions.
func (a *App) onExtensionsChanged() {
	if a == nil || a.extMgr == nil || a.tools == nil {
		return
	}
	a.extToolsMu.Lock()
	defer a.extToolsMu.Unlock()
	specs, err := a.extMgr.Tools(context.Background())
	if err != nil {
		a.log.Warn("sync extension tools failed", "err", err)
		return
	}
	if a.extToolNames == nil {
		a.extToolNames = map[string]bool{}
	}
	next := make(map[string]bool, len(specs))
	for _, spec := range specs {
		next[spec.Name] = true
		a.tools.Register(tool.ExtensionTool{
			Extension:     spec.Extension,
			ToolName:      spec.Tool,
			QualifiedName: spec.Name,
			Desc:          spec.Description,
			InputSchema:   spec.InputSchema,
			ToolTier:      spec.MinTier,
			ToolScopes:    spec.Scopes,
			Caller:        a.extMgr,
		})
	}
	for name := range a.extToolNames {
		if !next[name] {
			a.tools.Unregister(name)
		}
	}
	a.extToolNames = next
}
