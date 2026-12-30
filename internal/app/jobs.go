package app

import (
	"context"
	"errors"
	"strings"

	"peanuts/internal/channel"
	"peanuts/internal/schedule"
	"peanuts/internal/server"
)

var _ server.JobAdmin = (*App)(nil)

// ListJobs implements server.JobAdmin.
func (a *App) ListJobs(ctx context.Context) ([]server.JobView, error) {
	jobs, err := a.scheduler.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]server.JobView, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, jobView(j))
	}
	return out, nil
}

// CreateJob implements server.JobAdmin.
func (a *App) CreateJob(ctx context.Context, in server.JobInput) (server.JobView, error) {
	if in.Spec == nil {
		return server.JobView{}, server.NewBadRequest("spec is required")
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	job, err := a.scheduler.Create(ctx, strings.TrimSpace(in.Kind), specFromView(in.Spec), enabled)
	if err != nil {
		return server.JobView{}, mapJobError(err)
	}
	return jobView(job), nil
}

// UpdateJob implements server.JobAdmin with partial semantics: empty kind,
// nil spec and nil enabled keep the stored values.
func (a *App) UpdateJob(ctx context.Context, id string, in server.JobInput) (server.JobView, error) {
	existing, err := a.scheduler.Get(ctx, id)
	if err != nil {
		return server.JobView{}, mapJobError(err)
	}
	kind := strings.TrimSpace(in.Kind)
	if kind == "" {
		kind = existing.Kind
	}
	spec := existing.Spec
	if in.Spec != nil {
		spec = specFromView(in.Spec)
	}
	enabled := existing.Enabled
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	job, err := a.scheduler.Update(ctx, id, kind, spec, enabled)
	if err != nil {
		return server.JobView{}, mapJobError(err)
	}
	return jobView(job), nil
}

// DeleteJob implements server.JobAdmin.
func (a *App) DeleteJob(ctx context.Context, id string) error {
	return mapJobError(a.scheduler.Delete(ctx, id))
}

// RunJob implements server.JobAdmin.
func (a *App) RunJob(ctx context.Context, id string) (server.JobRunView, error) {
	res, err := a.scheduler.RunNow(ctx, id)
	if err != nil {
		return server.JobRunView{}, mapJobError(err)
	}
	return server.JobRunView{
		JobID:   res.JobID,
		Kind:    res.Kind,
		Summary: res.Summary,
		Error:   res.Error,
		RanAt:   res.RanAt,
	}, nil
}

func jobView(j schedule.Job) server.JobView {
	v := server.JobView{
		ID:        j.ID,
		Kind:      j.Kind,
		Enabled:   j.Enabled,
		LastRunAt: j.LastRunAt,
		NextRunAt: j.NextRunAt,
		CreatedAt: j.CreatedAt,
		UpdatedAt: j.UpdatedAt,
		Spec: server.JobSpecView{
			Trigger:  j.Spec.Trigger,
			Cron:     j.Spec.Cron,
			Every:    j.Spec.Every,
			At:       j.Spec.At,
			Occasion: j.Spec.Occasion,
			Note:     j.Spec.Note,
		},
	}
	if t := j.Spec.Target; t != nil {
		v.Spec.Target = &server.JobTargetView{
			ChannelID: t.ChannelID,
			Scope:     string(t.Scope),
			PeerID:    t.PeerID,
		}
	}
	return v
}

func specFromView(v *server.JobSpecView) schedule.JobSpec {
	if v == nil {
		return schedule.JobSpec{}
	}
	spec := schedule.JobSpec{
		Trigger:  strings.TrimSpace(v.Trigger),
		Cron:     strings.TrimSpace(v.Cron),
		Every:    strings.TrimSpace(v.Every),
		At:       strings.TrimSpace(v.At),
		Occasion: strings.TrimSpace(v.Occasion),
		Note:     strings.TrimSpace(v.Note),
	}
	if v.Target != nil {
		spec.Target = &schedule.Target{
			ChannelID: strings.TrimSpace(v.Target.ChannelID),
			Scope:     channel.Scope(strings.TrimSpace(v.Target.Scope)),
			PeerID:    strings.TrimSpace(v.Target.PeerID),
		}
	}
	return spec
}

func mapJobError(err error) error {
	switch {
	case err == nil:
		return nil
	case schedule.IsInvalid(err):
		return server.NewBadRequest(err.Error())
	case errors.Is(err, schedule.ErrNotFound):
		return server.NewNotFound("排期任务不存在")
	case errors.Is(err, schedule.ErrBusy):
		return server.NewConflict("任务正在运行中，请稍后再试")
	default:
		return err
	}
}
