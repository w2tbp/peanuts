package server

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// ExtensionToolView describes one tool exposed by an MCP extension.
type ExtensionToolView struct {
	Name           string          `json:"name"`
	Tool           string          `json:"tool"`
	Description    string          `json:"description"`
	InputSchema    json.RawMessage `json:"input_schema,omitempty"`
	MinTier        string          `json:"min_tier"`
	Scopes         []string        `json:"scopes"`
	Enabled        bool            `json:"enabled"`
	Configured     bool            `json:"configured"`
	DefaultMinTier string          `json:"default_min_tier"`
	DefaultScopes  []string        `json:"default_scopes"`
}

// ExtensionView is the admin snapshot of one MCP extension.
type ExtensionView struct {
	Name         string              `json:"name"`
	Description  string              `json:"description,omitempty"`
	Transport    string              `json:"transport"`
	Command      string              `json:"command,omitempty"`
	Args         []string            `json:"args,omitempty"`
	Env          map[string]string   `json:"env,omitempty"`
	URL          string              `json:"url,omitempty"`
	ConfigSchema json.RawMessage     `json:"config_schema,omitempty"`
	Config       map[string]any      `json:"config,omitempty"`
	Enabled      bool                `json:"enabled"`
	Status       string              `json:"status"`
	LastError    string              `json:"last_error,omitempty"`
	Tools        []ExtensionToolView `json:"tools"`
	CreatedAt    time.Time           `json:"created_at"`
	UpdatedAt    time.Time           `json:"updated_at"`
}

// ExtensionRequest is the POST/PUT /extensions body. Secret env values and
// secret config fields carrying "****" keep their stored values on update.
type ExtensionRequest struct {
	Name         string            `json:"name"`
	Description  string            `json:"description,omitempty"`
	Transport    string            `json:"transport"`
	Command      string            `json:"command,omitempty"`
	Args         []string          `json:"args,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	URL          string            `json:"url,omitempty"`
	ConfigSchema json.RawMessage   `json:"config_schema,omitempty"`
	Config       map[string]any    `json:"config,omitempty"`
	Enabled      *bool             `json:"enabled,omitempty"`
}

// ExtensionToolPatch is the PUT /tools/{name} body for extension tools.
type ExtensionToolPatch struct {
	MinTier *string   `json:"min_tier,omitempty"`
	Scopes  *[]string `json:"scopes,omitempty"`
	Enabled *bool     `json:"enabled,omitempty"`
}

// ExtensionAdmin manages MCP extensions and their tool policies.
type ExtensionAdmin interface {
	Extensions(ctx context.Context) ([]ExtensionView, error)
	InstallExtension(ctx context.Context, req ExtensionRequest) (ExtensionView, error)
	UpdateExtension(ctx context.Context, name string, req ExtensionRequest) (ExtensionView, error)
	UninstallExtension(ctx context.Context, name string) error
	EnableExtension(ctx context.Context, name string) (ExtensionView, error)
	DisableExtension(ctx context.Context, name string) (ExtensionView, error)
	ReloadExtension(ctx context.Context, name string) (ExtensionView, error)
	UpdateExtensionTool(ctx context.Context, name string, patch ExtensionToolPatch) (ExtensionView, error)
}

func normalizeExtensionView(v ExtensionView) ExtensionView {
	if v.Tools == nil {
		v.Tools = []ExtensionToolView{}
	}
	for i := range v.Tools {
		if v.Tools[i].Scopes == nil {
			v.Tools[i].Scopes = []string{}
		}
		if v.Tools[i].DefaultScopes == nil {
			v.Tools[i].DefaultScopes = []string{"both"}
		}
		if v.Tools[i].DefaultMinTier == "" {
			v.Tools[i].DefaultMinTier = "owner"
		}
	}
	return v
}

func (s *Server) handleExtensionsList(w http.ResponseWriter, r *http.Request) {
	if s.opts.ExtensionAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	list, err := s.opts.ExtensionAdmin.Extensions(r.Context())
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	if list == nil {
		list = []ExtensionView{}
	}
	for i := range list {
		list[i] = normalizeExtensionView(list[i])
	}
	writeJSON(w, http.StatusOK, map[string]any{"extensions": list})
}

func (s *Server) handleExtensionInstall(w http.ResponseWriter, r *http.Request) {
	if s.opts.ExtensionAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	var req ExtensionRequest
	if err := decodeAdminJSON(w, r, &req, true); err != nil {
		s.writeAdminError(w, NewBadRequest(err.Error()))
		return
	}
	view, err := s.opts.ExtensionAdmin.InstallExtension(r.Context(), req)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, normalizeExtensionView(view))
}

func (s *Server) handleExtensionUpdate(w http.ResponseWriter, r *http.Request) {
	if s.opts.ExtensionAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	name := r.PathValue("name")
	var req ExtensionRequest
	if err := decodeAdminJSON(w, r, &req, true); err != nil {
		s.writeAdminError(w, NewBadRequest(err.Error()))
		return
	}
	view, err := s.opts.ExtensionAdmin.UpdateExtension(r.Context(), name, req)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, normalizeExtensionView(view))
}

func (s *Server) handleExtensionUninstall(w http.ResponseWriter, r *http.Request) {
	if s.opts.ExtensionAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	name := r.PathValue("name")
	if err := s.opts.ExtensionAdmin.UninstallExtension(r.Context(), name); err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": name})
}

func (s *Server) handleExtensionEnable(w http.ResponseWriter, r *http.Request) {
	s.handleExtensionAction(w, r, "enable")
}

func (s *Server) handleExtensionDisable(w http.ResponseWriter, r *http.Request) {
	s.handleExtensionAction(w, r, "disable")
}

func (s *Server) handleExtensionReload(w http.ResponseWriter, r *http.Request) {
	s.handleExtensionAction(w, r, "reload")
}

func (s *Server) handleExtensionAction(w http.ResponseWriter, r *http.Request, action string) {
	if s.opts.ExtensionAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	name := r.PathValue("name")
	var (
		view ExtensionView
		err  error
	)
	switch action {
	case "enable":
		view, err = s.opts.ExtensionAdmin.EnableExtension(r.Context(), name)
	case "disable":
		view, err = s.opts.ExtensionAdmin.DisableExtension(r.Context(), name)
	case "reload":
		view, err = s.opts.ExtensionAdmin.ReloadExtension(r.Context(), name)
	}
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, normalizeExtensionView(view))
}

func (s *Server) handleExtensionToolUpdate(w http.ResponseWriter, r *http.Request) {
	if s.opts.ExtensionAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	name := r.PathValue("name")
	var patch ExtensionToolPatch
	if err := decodeAdminJSON(w, r, &patch, true); err != nil {
		s.writeAdminError(w, NewBadRequest(err.Error()))
		return
	}
	if patch.MinTier == nil && patch.Scopes == nil && patch.Enabled == nil {
		s.writeAdminError(w, NewBadRequest("没有需要更新的工具配置"))
		return
	}
	view, err := s.opts.ExtensionAdmin.UpdateExtensionTool(r.Context(), name, patch)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, normalizeExtensionView(view))
}
