package app

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"peanuts/internal/config"
	"peanuts/internal/server"
)

var providerNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Providers implements server.ProviderAdmin.
func (a *App) Providers() []server.ProviderView {
	snap := a.cfgMgr.Current().Config()
	names := make([]string, 0, len(snap.LLM.Providers))
	for name := range snap.LLM.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]server.ProviderView, 0, len(names))
	for _, name := range names {
		out = append(out, a.providerView(name))
	}
	return out
}

func (a *App) providerView(name string) server.ProviderView {
	snap := a.cfgMgr.Current()
	pc, ok := snap.Config().LLM.Providers[name]
	if !ok {
		return server.ProviderView{Name: name}
	}
	sources := map[string]string{}
	locked := map[string]string{}
	for _, f := range []string{"type", "base_url", "api_key", "models"} {
		key := providerSettingKey(name, f)
		s := snap.Source(key)
		sources[f] = s
		if s == "file" || s == "env" {
			locked[f] = s
		}
	}
	return server.ProviderView{
		Name:              name,
		Type:              pc.Type,
		BaseURL:           pc.EffectiveBaseURL(),
		ConfiguredBaseURL: pc.BaseURL,
		APIKey:            secretView(pc.APIKey),
		HasAPIKey:         pc.APIKey != "",
		Models:            append([]string{}, pc.Models...),
		IsDefault:         name == snap.Config().LLM.DefaultProvider,
		Sources:           sources,
		Locked:            locked,
	}
}

func secretView(v string) string {
	if v == "" {
		return ""
	}
	return server.MaskedSecret
}

func providerSettingKey(name, field string) string {
	return "llm.providers." + name + "." + field
}

func validateProviderName(name string) error {
	if !providerNameRe.MatchString(name) {
		return server.NewBadRequest("提供方名称仅支持字母、数字、下划线和连字符")
	}
	return nil
}

func (a *App) CreateProvider(ctx context.Context, name string, req server.ProviderUpdate) (server.ProviderView, error) {
	if err := validateProviderName(name); err != nil {
		return server.ProviderView{}, err
	}
	if name == "" {
		return server.ProviderView{}, server.NewBadRequest("请填写提供方名称")
	}
	if _, exists := a.cfgMgr.Current().Config().LLM.Providers[name]; exists {
		return server.ProviderView{}, server.NewConflict("提供方 " + name + " 已存在")
	}
	if req.Type == nil || strings.TrimSpace(*req.Type) == "" {
		t := config.ProviderOpenAICompatible
		req.Type = &t
	}
	if _, err := a.applyProviderUpdate(ctx, name, req); err != nil {
		return server.ProviderView{}, err
	}
	return a.providerView(name), nil
}

func (a *App) UpdateProvider(ctx context.Context, name string, req server.ProviderUpdate) (server.ProviderView, error) {
	if err := validateProviderName(name); err != nil {
		return server.ProviderView{}, err
	}
	if _, exists := a.cfgMgr.Current().Config().LLM.Providers[name]; !exists {
		return server.ProviderView{}, server.NewNotFound("提供方不存在: " + name)
	}
	if _, err := a.applyProviderUpdate(ctx, name, req); err != nil {
		return server.ProviderView{}, err
	}
	return a.providerView(name), nil
}

func (a *App) applyProviderUpdate(ctx context.Context, name string, req server.ProviderUpdate) (bool, error) {
	set := map[string]json.RawMessage{}
	add := func(field string, val any) error {
		b, err := json.Marshal(val)
		if err != nil {
			return err
		}
		set[providerSettingKey(name, field)] = b
		return nil
	}
	if req.Type != nil {
		if err := add("type", strings.TrimSpace(*req.Type)); err != nil {
			return false, err
		}
	}
	if req.BaseURL != nil {
		if err := add("base_url", strings.TrimSpace(*req.BaseURL)); err != nil {
			return false, err
		}
	}
	if req.APIKey != nil && strings.TrimSpace(*req.APIKey) != server.MaskedSecret {
		if err := add("api_key", strings.TrimSpace(*req.APIKey)); err != nil {
			return false, err
		}
	}
	if req.Models != nil {
		models := make([]string, 0, len(*req.Models))
		for _, m := range *req.Models {
			m = strings.TrimSpace(m)
			if m != "" {
				models = append(models, m)
			}
		}
		if err := add("models", models); err != nil {
			return false, err
		}
	}
	if len(set) == 0 {
		return false, nil
	}
	if _, err := a.UpdateSettings(ctx, server.SettingsUpdate{Set: set}); err != nil {
		return false, err
	}
	return true, nil
}

func (a *App) DeleteProvider(ctx context.Context, name string) error {
	cfg := a.cfgMgr.Current().Config()
	if _, exists := cfg.LLM.Providers[name]; !exists {
		return server.NewNotFound("提供方不存在: " + name)
	}
	if name == cfg.LLM.DefaultProvider {
		return server.NewConflict("不能删除当前默认提供方，请先切换默认提供方")
	}
	prefix := "llm.providers." + name + "."
	sources := a.cfgMgr.Current().Sources()
	var unset []string
	for k, src := range sources {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		if src == "file" || src == "env" {
			return server.NewLockedError(k, src, fmt.Sprintf("配置项 %s 由 %s 锁定，无法删除", k, src))
		}
		if src == "db" {
			unset = append(unset, k)
		}
	}
	if len(unset) == 0 {
		return server.NewBadRequest("该提供方由配置或环境变量定义，无法在页面删除")
	}
	sort.Strings(unset)
	_, err := a.UpdateSettings(ctx, server.SettingsUpdate{Unset: unset})
	return err
}

func (a *App) ProbeProvider(ctx context.Context, name string) (server.ProviderProbeResult, error) {
	if _, exists := a.cfgMgr.Current().Config().LLM.Providers[name]; !exists {
		return server.ProviderProbeResult{}, server.NewNotFound("提供方不存在: " + name)
	}
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	models, err := a.providerMgr.Probe(probeCtx, name)
	if err != nil {
		return server.ProviderProbeResult{}, server.NewBadGateway(fmt.Sprintf("连接失败: %v", err))
	}
	return server.ProviderProbeResult{
		OK:      true,
		Models:  models,
		Message: fmt.Sprintf("连接正常，可用模型 %d 个", models),
	}, nil
}
