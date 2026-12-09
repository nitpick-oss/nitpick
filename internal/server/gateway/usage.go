package gateway

import (
	"context"
	"fmt"
	"time"
)

// UsageLine is spend grouped by one key, over a period.
type UsageLine struct {
	Key          string  `json:"key"`
	Calls        int64   `json:"calls"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

// Report is the ledger summed over a period, by person, by model and by day.
type Report struct {
	From      time.Time   `json:"from"`
	To        time.Time   `json:"to"`
	TotalUSD  float64     `json:"total_usd"`
	Calls     int64       `json:"calls"`
	Estimated int64       `json:"estimated_calls"`
	People    []UsageLine `json:"by_person"`
	Models    []UsageLine `json:"by_model"`
	Days      []UsageLine `json:"by_day"`
}

// MaxReportDays bounds a report, so a request cannot ask the ledger to sum years.
const MaxReportDays = 366

type usageSum struct {
	Key          string `gorm:"column:key_name"`
	Calls        int64
	InputTokens  int64
	OutputTokens int64
	CostMicro    int64
}

func lines(rows []usageSum) []UsageLine {
	out := make([]UsageLine, 0, len(rows))
	for _, r := range rows {
		out = append(out, UsageLine{Key: r.Key, Calls: r.Calls, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, CostUSD: Money(r.CostMicro).Dollars()})
	}
	return out
}

// UsageReport sums the ledger from from to to. A subject limits it to one person.
func (s *Store) UsageReport(ctx context.Context, from, to time.Time, subject string) (Report, error) {
	from, to = from.UTC(), to.UTC()
	if !to.After(from) {
		return Report{}, invalid("the period must end after it starts")
	}
	if to.Sub(from) > MaxReportDays*24*time.Hour {
		return Report{}, invalid("a report covers at most %d days", MaxReportDays)
	}
	group := func(expr string) ([]usageSum, error) {
		var rows []usageSum
		q := s.db.WithContext(ctx).Model(&ledgerRow{}).Where("created_at >= ? AND created_at < ?", from, to)
		if subject != "" {
			q = q.Where("subject = ?", subject)
		}
		err := q.Select(expr + " AS key_name, COUNT(*) AS calls, COALESCE(SUM(input_tokens),0) AS input_tokens, " +
			"COALESCE(SUM(output_tokens),0) AS output_tokens, COALESCE(SUM(cost_micro),0) AS cost_micro").
			Group(expr).Order("cost_micro DESC").Limit(200).Scan(&rows).Error
		if err != nil {
			return nil, fmt.Errorf("sum the ledger: %w", err)
		}
		return rows, nil
	}
	rep := Report{From: from, To: to}
	people, err := group("subject")
	if err != nil {
		return Report{}, err
	}
	models, err := group("model")
	if err != nil {
		return Report{}, err
	}
	rep.People, rep.Models = lines(people), lines(models)
	var totals struct {
		Calls     int64
		CostMicro int64
	}
	q := s.db.WithContext(ctx).Model(&ledgerRow{}).Where("created_at >= ? AND created_at < ?", from, to)
	if subject != "" {
		q = q.Where("subject = ?", subject)
	}
	if err := q.Select("COUNT(*) AS calls, COALESCE(SUM(cost_micro),0) AS cost_micro").Scan(&totals).Error; err != nil {
		return Report{}, fmt.Errorf("sum the ledger: %w", err)
	}
	rep.Calls, rep.TotalUSD = totals.Calls, Money(totals.CostMicro).Dollars()
	est := s.db.WithContext(ctx).Model(&ledgerRow{}).Where("created_at >= ? AND created_at < ? AND outcome = ?", from, to, OutcomeEstimated)
	if subject != "" {
		est = est.Where("subject = ?", subject)
	}
	if err := est.Count(&rep.Estimated).Error; err != nil {
		return Report{}, fmt.Errorf("count the estimated calls: %w", err)
	}
	// Days are summed in Go from the rows' own timestamps, because SQL's date functions differ
	// between Postgres and MySQL and a day here is always a UTC day. The rows are read as a stream and
	// folded as they come, so the days always add up to the totals above, however many rows there are,
	// and memory holds one entry for each day and not one for each call.
	type ledgerPoint struct {
		CreatedAt                 time.Time
		InputTokens, OutputTokens int64
		CostMicro                 int64
	}
	dq := s.db.WithContext(ctx).Model(&ledgerRow{}).Where("created_at >= ? AND created_at < ?", from, to)
	if subject != "" {
		dq = dq.Where("subject = ?", subject)
	}
	cursor, err := dq.Select("created_at, input_tokens, output_tokens, cost_micro").Order("created_at").Rows()
	if err != nil {
		return Report{}, fmt.Errorf("sum the ledger by day: %w", err)
	}
	defer func() { _ = cursor.Close() }()
	byDay := map[string]*usageSum{}
	var order []string
	for cursor.Next() {
		var r ledgerPoint
		if err := s.db.WithContext(ctx).ScanRows(cursor, &r); err != nil {
			return Report{}, fmt.Errorf("read the ledger by day: %w", err)
		}
		k := r.CreatedAt.UTC().Format("2006-01-02")
		d := byDay[k]
		if d == nil {
			d = &usageSum{Key: k}
			byDay[k] = d
			order = append(order, k)
		}
		d.Calls++
		d.InputTokens += r.InputTokens
		d.OutputTokens += r.OutputTokens
		d.CostMicro += r.CostMicro
	}
	if err := cursor.Err(); err != nil {
		return Report{}, fmt.Errorf("read the ledger by day: %w", err)
	}
	days := make([]usageSum, 0, len(order))
	for _, k := range order {
		days = append(days, *byDay[k])
	}
	rep.Days = lines(days)
	return rep, nil
}
