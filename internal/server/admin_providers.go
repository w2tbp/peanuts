package server

import (
	"context"
	"net/http"
	"strings"
)

// ProviderView describes one configured LLM provider for the admin console.
type ProviderView struct {
	Name              string            `json:"name"`
	Type              string            `json:"type"`
	BaseURL           string            `json:"base_url,omitempty"` // effective endpoint
	ConfiguredBaseURL string            `json:"configured_base_url,omitempty"`
	APIKey            string            `json:"api_key"` // masked when set
	HasAPIKey         bool              `json:"has_api_key"`
	Models            []string          `json:"models"`
	IsDefault         bool              `json:"is_default"`
	Sources           map[string]string `json:"sources"`
	Locked            map[string]string `json:"locked"`
}

// ProviderUpdate holds editable provider fields. Absent fields stay unchanged;
// api_key equal to MaskedSecret is ignored.
type ProviderUpdate struct {
	Type    *string   `json:"type,omitempty"`
	BaseURL *string   `json:"base_url,omitempty"`
	APIKey  *string   `json:"api_key,omitempty"`
	Models  *[]string `json:"models,omitempty"`
}

// ProviderProbeResult is the outcome of testing a provider's connectivity.
type ProviderProbeResult struct {
	OK      bool   `json:"ok"`
	Models  int    `json:"models,omitempty"`
	Message string `json:"message,omitempty"`
}

// ProviderAdmin manages LLM provider configuration from the admin console.
type ProviderAdmin interface {
	Providers() []ProviderView
	CreateProvider(ctx context.Context, name string, req ProviderUpdate) (ProviderView, error)
	UpdateProvider(ctx context.Context, name string, req ProviderUpdate) (ProviderView, error)
	DeleteProvider(ctx context.Context, name string) error
	ProbeProvider(ctx context.Context, name string) (ProviderProbeResult, error)
}

func (s *Server) handleProvidersList(w http.ResponseWriter, r *http.Request) {
	if s.opts.ProviderAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": s.opts.ProviderAdmin.Providers()})
}

func (s *Server) handleProviderCreate(w http.ResponseWriter, r *http.Request) {
	if s.opts.ProviderAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	var req struct {
		Name string `json:"name"`
		ProviderUpdate
	}
	if err := decodeAdminJSON(w, r, &req, true); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid json body: " + err.Error()})
		return
	}
	view, err := s.opts.ProviderAdmin.CreateProvider(r.Context(), strings.TrimSpace(req.Name), req.ProviderUpdate)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

func (s *Server) handleProviderPatch(w http.ResponseWriter, r *http.Request) {
	if s.opts.ProviderAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "provider name is required"})
		return
	}
	var req ProviderUpdate
	if err := decodeAdminJSON(w, r, &req, true); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid json body: " + err.Error()})
		return
	}
	view, err := s.opts.ProviderAdmin.UpdateProvider(r.Context(), name, req)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleProviderDelete(w http.ResponseWriter, r *http.Request) {
	if s.opts.ProviderAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "provider name is required"})
		return
	}
	if err := s.opts.ProviderAdmin.DeleteProvider(r.Context(), name); err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": name})
}

func (s *Server) handleProviderProbe(w http.ResponseWriter, r *http.Request) {
	if s.opts.ProviderAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "provider name is required"})
		return
	}
	res, err := s.opts.ProviderAdmin.ProbeProvider(r.Context(), name)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	status := http.StatusOK
	if !res.OK {
		status = http.StatusBadGateway
	}
	writeJSON(w, status, res)
}
