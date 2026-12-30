package app

import (
	"context"
	"testing"
	"time"

	"peanuts/internal/usage"
)

func TestAdminUsageTrend(t *testing.T) {
	env := newTestEnv(t, nil)
	defer env.app.Close()
	a := env.app
	ctx := context.Background()
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, now.Location())

	records := []usage.Record{
		{SessionID: "s1", ChannelID: "qq-main", Provider: "deepseek", Model: "chat", InputTokens: 100, OutputTokens: 20, CachedTokens: 5, DurationMS: 400, CreatedAt: today},
		{SessionID: "s1", ChannelID: "qq-main", Provider: "deepseek", Model: "chat", InputTokens: 40, OutputTokens: 10, DurationMS: 300, IsError: true, CreatedAt: today},
		{SessionID: "s2", ChannelID: "qq-main", Provider: "deepseek", Model: "chat", InputTokens: 60, OutputTokens: 30, DurationMS: 600, CreatedAt: today.AddDate(0, 0, -2)},
		{SessionID: "s2", ChannelID: "qq-main", Provider: "deepseek", Model: "chat", InputTokens: 999, OutputTokens: 999, DurationMS: 999, CreatedAt: today.AddDate(0, 0, -30)},
	}
	for _, r := range records {
		if err := a.db.RecordUsage(ctx, r); err != nil {
			t.Fatalf("RecordUsage: %v", err)
		}
	}

	view, err := a.UsageTrend(ctx, 7)
	if err != nil {
		t.Fatalf("UsageTrend: %v", err)
	}
	if view.Days != 7 || len(view.Series) != 7 {
		t.Fatalf("days=%d series=%d", view.Days, len(view.Series))
	}
	if view.To != today.Format("2006-01-02") || view.From != today.AddDate(0, 0, -6).Format("2006-01-02") {
		t.Errorf("range = %s..%s", view.From, view.To)
	}
	if view.Totals.Turns != 3 || view.Totals.Errors != 1 || view.Totals.InputTokens != 200 || view.Totals.OutputTokens != 60 || view.Totals.CachedTokens != 5 || view.Totals.DurationMS != 1300 {
		t.Errorf("totals = %+v", view.Totals)
	}
	last := view.Series[6]
	if last.Day != today.Format("2006-01-02") || last.Turns != 2 || last.Errors != 1 || last.InputTokens != 140 {
		t.Errorf("today = %+v", last)
	}
	dayMinus2 := view.Series[4]
	if dayMinus2.Turns != 1 || dayMinus2.InputTokens != 60 || dayMinus2.OutputTokens != 30 {
		t.Errorf("day -2 = %+v", dayMinus2)
	}
	if view.Series[0].Turns != 0 || view.Series[0].Day != today.AddDate(0, 0, -6).Format("2006-01-02") {
		t.Errorf("zero day = %+v", view.Series[0])
	}

	// The 30-day window starts at today-29, so the 30-day-old record stays out.
	view30, err := a.UsageTrend(ctx, 30)
	if err != nil || len(view30.Series) != 30 {
		t.Fatalf("30-day view = %d series, err=%v", len(view30.Series), err)
	}
	if view30.Totals.Turns != 3 || view30.Totals.InputTokens != 200 {
		t.Errorf("30-day totals = %+v", view30.Totals)
	}
	// The 90-day window includes the older record.
	view90, err := a.UsageTrend(ctx, 90)
	if err != nil || len(view90.Series) != 90 {
		t.Fatalf("90-day view = %d series, err=%v", len(view90.Series), err)
	}
	if view90.Totals.Turns != 4 || view90.Totals.InputTokens != 1199 {
		t.Errorf("90-day totals = %+v", view90.Totals)
	}
}
