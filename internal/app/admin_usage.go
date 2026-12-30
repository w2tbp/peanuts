package app

import (
	"context"
	"time"

	"peanuts/internal/server"
)

var _ server.UsageAdmin = (*App)(nil)

// UsageTrend implements server.UsageAdmin over the last days local-calendar
// days, including today, filling zero rows for days without usage.
func (a *App) UsageTrend(ctx context.Context, days int) (server.UsageView, error) {
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	from := today.AddDate(0, 0, -(days - 1))
	toExclusive := today.AddDate(0, 0, 1)

	rows, err := a.db.UsageDaily(ctx, from.Unix(), toExclusive.Unix())
	if err != nil {
		return server.UsageView{}, err
	}
	byDay := make(map[string]server.UsageDayView, len(rows))
	for _, row := range rows {
		byDay[row.Day] = server.UsageDayView{
			Day:          row.Day,
			Turns:        row.Turns,
			Errors:       row.Errors,
			InputTokens:  row.InputTokens,
			OutputTokens: row.OutputTokens,
			CachedTokens: row.CachedTokens,
			DurationMS:   row.DurationMS,
		}
	}
	view := server.UsageView{
		Days:   days,
		From:   from.Format("2006-01-02"),
		To:     today.Format("2006-01-02"),
		Series: make([]server.UsageDayView, 0, days),
	}
	for i := 0; i < days; i++ {
		day := from.AddDate(0, 0, i).Format("2006-01-02")
		item, ok := byDay[day]
		if !ok {
			item = server.UsageDayView{Day: day}
		}
		view.Series = append(view.Series, item)
		view.Totals.Turns += item.Turns
		view.Totals.Errors += item.Errors
		view.Totals.InputTokens += item.InputTokens
		view.Totals.OutputTokens += item.OutputTokens
		view.Totals.CachedTokens += item.CachedTokens
		view.Totals.DurationMS += item.DurationMS
	}
	return view, nil
}
