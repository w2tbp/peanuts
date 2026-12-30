package storage

import (
	"context"
	"testing"
	"time"

	"peanuts/internal/usage"
)

func TestUsageDailyAggregatesLocalDays(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	day1 := time.Date(2026, 3, 1, 10, 0, 0, 0, time.Local)
	records := []usage.Record{
		{SessionID: "s1", ChannelID: "qq-main", Provider: "deepseek", Model: "chat", InputTokens: 100, OutputTokens: 20, CachedTokens: 10, DurationMS: 500, CreatedAt: day1},
		{SessionID: "s1", ChannelID: "qq-main", Provider: "deepseek", Model: "chat", InputTokens: 50, OutputTokens: 5, DurationMS: 300, CreatedAt: day1.Add(2 * time.Hour)},
		{SessionID: "s2", ChannelID: "qq-main", Provider: "deepseek", Model: "reasoner", InputTokens: 30, OutputTokens: 10, DurationMS: 700, IsError: true, CreatedAt: day1.Add(26 * time.Hour)},
		{SessionID: "s1", ChannelID: "qq-main", Provider: "deepseek", Model: "chat", InputTokens: 999, OutputTokens: 999, DurationMS: 999, CreatedAt: day1.AddDate(0, 0, -5)}, // outside range
	}
	for _, r := range records {
		if err := db.RecordUsage(ctx, r); err != nil {
			t.Fatalf("RecordUsage: %v", err)
		}
	}
	day2 := day1.Add(26 * time.Hour)
	from := time.Date(day1.Year(), day1.Month(), day1.Day(), 0, 0, 0, 0, time.Local)
	to := from.AddDate(0, 0, 3)
	got, err := db.UsageDaily(ctx, from.Unix(), to.Unix())
	if err != nil {
		t.Fatalf("UsageDaily: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("rows = %+v, want 2 days", got)
	}
	if got[0].Day != day1.Format("2006-01-02") || got[0].Turns != 2 || got[0].Errors != 0 ||
		got[0].InputTokens != 150 || got[0].OutputTokens != 25 || got[0].CachedTokens != 10 || got[0].DurationMS != 800 {
		t.Errorf("day1 = %+v", got[0])
	}
	if got[1].Day != day2.Format("2006-01-02") || got[1].Turns != 1 || got[1].Errors != 1 ||
		got[1].InputTokens != 30 || got[1].OutputTokens != 10 || got[1].DurationMS != 700 {
		t.Errorf("day2 = %+v", got[1])
	}
	// Empty range returns no rows and no error.
	if empty, err := db.UsageDaily(ctx, 0, 1); err != nil || len(empty) != 0 {
		t.Errorf("empty range = %+v, %v", empty, err)
	}
}
