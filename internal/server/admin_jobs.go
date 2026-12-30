package server

import (
	"context"
	"net/http"
	"strings"
	"time"
)

// JobTargetView is the destination of a proactive or digest job.
type JobTargetView struct {
	ChannelID string `json:"channel_id"`
	Scope     string `json:"scope"`
	PeerID    string `json:"peer_id"`
}

// JobSpecView is the editable schedule definition of a job.
type JobSpecView struct {
	Trigger  string         `json:"trigger"`
	Cron     string         `json:"cron,omitempty"`
	Every    string         `json:"every,omitempty"`
	At       string         `json:"at,omitempty"`
	Target   *JobTargetView `json:"target,omitempty"`
	Occasion string         `json:"occasion,omitempty"`
	Note     string         `json:"note,omitempty"`
}

// JobView is one persisted schedule entry.
type JobView struct {
	ID        string      `json:"id"`
	Kind      string      `json:"kind"`
	Spec      JobSpecView `json:"spec"`
	Enabled   bool        `json:"enabled"`
	LastRunAt *time.Time  `json:"last_run_at,omitempty"`
	NextRunAt *time.Time  `json:"next_run_at,omitempty"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
}

// JobInput is the create/update payload. On PATCH, empty Kind and nil Spec
// keep the existing values; nil Enabled keeps the existing state.
type JobInput struct {
	Kind    string       `json:"kind"`
	Spec    *JobSpecView `json:"spec"`
	Enabled *bool        `json:"enabled,omitempty"`
}

// JobRunView is the result of manually running a job.
type JobRunView struct {
	JobID   string    `json:"job_id"`
	Kind    string    `json:"kind"`
	Summary string    `json:"summary"`
	Error   string    `json:"error,omitempty"`
	RanAt   time.Time `json:"ran_at"`
}

// JobAdmin manages schedule jobs and manual runs.
type JobAdmin interface {
	ListJobs(ctx context.Context) ([]JobView, error)
	CreateJob(ctx context.Context, in JobInput) (JobView, error)
	UpdateJob(ctx context.Context, id string, in JobInput) (JobView, error)
	DeleteJob(ctx context.Context, id string) error
	RunJob(ctx context.Context, id string) (JobRunView, error)
}

func (s *Server) handleJobsList(w http.ResponseWriter, r *http.Request) {
	if s.opts.JobAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	jobs, err := s.opts.JobAdmin.ListJobs(r.Context())
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	if jobs == nil {
		jobs = []JobView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

func (s *Server) handleJobsCreate(w http.ResponseWriter, r *http.Request) {
	if s.opts.JobAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	var in JobInput
	if err := decodeAdminJSON(w, r, &in, true); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: err.Error()})
		return
	}
	if strings.TrimSpace(in.Kind) == "" || in.Spec == nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "kind and spec are required"})
		return
	}
	job, err := s.opts.JobAdmin.CreateJob(r.Context(), in)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, job)
}

func (s *Server) handleJobUpdate(w http.ResponseWriter, r *http.Request) {
	if s.opts.JobAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "job id is required"})
		return
	}
	var in JobInput
	if err := decodeAdminJSON(w, r, &in, true); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: err.Error()})
		return
	}
	job, err := s.opts.JobAdmin.UpdateJob(r.Context(), id, in)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleJobDelete(w http.ResponseWriter, r *http.Request) {
	if s.opts.JobAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "job id is required"})
		return
	}
	if err := s.opts.JobAdmin.DeleteJob(r.Context(), id); err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleJobRun(w http.ResponseWriter, r *http.Request) {
	if s.opts.JobAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "job id is required"})
		return
	}
	res, err := s.opts.JobAdmin.RunJob(r.Context(), id)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
