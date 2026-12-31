package analytics

import (
	"strings"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/httpx"
)

// Fields are the columns a report can be filtered and grouped by.
var Fields = []string{
	"paste_key", "paste_visibility", "paste_user_id", "visit_type",
	"country", "region", "city", "visitor_user_id", "browser", "device_type", "os",
	"referer_host", "acquisition", "is_bot",
}

func isField(name string) bool {
	for _, f := range Fields {
		if f == name {
			return true
		}
	}
	return false
}

// Filters are column = value conditions, kept in the order they were set.
type Filters struct {
	keys   []string
	values map[string]string
}

// Set adds or replaces a condition; a replaced one keeps its place.
func (f *Filters) Set(key, value string) {
	if f.values == nil {
		f.values = map[string]string{}
	}
	if _, ok := f.values[key]; !ok {
		f.keys = append(f.keys, key)
	}
	f.values[key] = value
}

// Remove drops a condition.
func (f *Filters) Remove(key string) {
	if _, ok := f.values[key]; !ok {
		return
	}
	delete(f.values, key)
	for i, k := range f.keys {
		if k == key {
			f.keys = append(f.keys[:i], f.keys[i+1:]...)
			break
		}
	}
}

// Each calls fn for every condition in order.
func (f *Filters) Each(fn func(key, value string)) {
	for _, k := range f.keys {
		fn(k, f.values[k])
	}
}

// Query is a report request (the Java AnalyticsQuery).
type Query struct {
	From, To         time.Time
	Interval         string // hour, day (default), week or month
	GroupBy          string // a column of Fields (default country)
	IncludeSummary   bool
	IncludeBreakdown bool
	Filters          Filters
}

// QueryFrom reads a report request: from/to (ISO-8601 instants; the last 30 days by default, swapped when reversed),
// interval, group_by, include_summary, include_breakdown and one optional filter per column.
func QueryFrom(c *httpx.Ctx, now time.Time) *Query {
	q := &Query{From: now.Add(-30 * 24 * time.Hour), To: now, Interval: "day", GroupBy: "country",
		IncludeSummary: true, IncludeBreakdown: true}
	q.From = parseInstant(c.Query("from"), q.From)
	q.To = parseInstant(c.Query("to"), q.To)
	if q.From.After(q.To) {
		q.From, q.To = q.To, q.From
	}
	switch c.Query("interval") {
	case "hour", "day", "week", "month":
		q.Interval = c.Query("interval")
	}
	if g := c.Query("group_by"); isField(g) {
		q.GroupBy = g
	}
	q.IncludeSummary = !strings.EqualFold(queryOr(c, "include_summary", "true"), "false")
	q.IncludeBreakdown = !strings.EqualFold(queryOr(c, "include_breakdown", "true"), "false")
	for _, f := range Fields {
		if v := c.Query(f); strings.TrimSpace(v) != "" {
			q.Filters.Set(f, strings.TrimSpace(v))
		}
	}
	return q
}

func queryOr(c *httpx.Ctx, name, def string) string {
	if c.QueryHas(name) {
		return c.Query(name)
	}
	return def
}

func parseInstant(v string, fallback time.Time) time.Time {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return fallback
	}
	return t
}

// Response is a report (the Java AnalyticsResponse).
type Response struct {
	TotalVisits        int64            `json:"total_visits"`
	UniqueVisitors     int64            `json:"unique_visitors"`
	BotVisits          int64            `json:"bot_visits"`
	BotTrackingEnabled bool             `json:"bot_tracking_enabled"`
	Series             []SeriesPoint    `json:"series"`
	Breakdown          []BreakdownPoint `json:"breakdown"`
}

// SeriesPoint is the visits of one time bucket.
type SeriesPoint struct {
	Bucket         string `json:"bucket"`
	Visits         int64  `json:"visits"`
	UniqueVisitors int64  `json:"unique_visitors"`
}

// BreakdownPoint is the visits of one value of the grouped column.
type BreakdownPoint struct {
	Value          string `json:"value"`
	Visits         int64  `json:"visits"`
	UniqueVisitors int64  `json:"unique_visitors"`
}

func escape(v string) string {
	return strings.ReplaceAll(strings.ReplaceAll(v, `\`, `\\`), "'", `\'`)
}

// Where returns the WHERE clause of a report.
func (s *Service) Where(q *Query) string {
	clauses := []string{
		"visited_at >= parseDateTime64BestEffort('" + q.From.UTC().Format(clickHouseTime) + "')",
		"visited_at <= parseDateTime64BestEffort('" + q.To.UTC().Format(clickHouseTime) + "')",
	}
	if !s.trackBots {
		clauses = append(clauses, "is_bot = 0")
	}
	q.Filters.Each(func(field, value string) {
		if field == "is_bot" {
			bot := "0"
			if strings.EqualFold(value, "true") || value == "1" {
				bot = "1"
			}
			clauses = append(clauses, "is_bot = "+bot)
			return
		}
		clauses = append(clauses, field+" = '"+escape(value)+"'")
	})
	return " WHERE " + strings.Join(clauses, " AND ")
}

// Query runs a report: totals and a time series (unless include_summary=false) and the top 25 values of the
// grouped column (unless include_breakdown=false).
func (s *Service) Query(q *Query) (*Response, error) {
	if !s.trackBots {
		q.Filters.Remove("is_bot")
		if q.GroupBy == "is_bot" {
			q.GroupBy = "country"
		}
	}
	where := s.Where(q)
	r := &Response{BotTrackingEnabled: s.trackBots, Series: []SeriesPoint{}, Breakdown: []BreakdownPoint{}}
	if q.IncludeSummary {
		botVisits := ""
		if s.trackBots {
			botVisits = ", countIf(is_bot = 1) AS bot_visits"
		}
		body, err := s.execute("SELECT count() AS total_visits, uniqExact(ip_hash) AS unique_visitors"+botVisits+
			" FROM "+s.fullTable()+where+" FORMAT JSONEachRow", "")
		if err != nil {
			return nil, err
		}
		totals, err := rows(body)
		if err != nil {
			return nil, err
		}
		if len(totals) > 0 {
			if r.TotalVisits, err = long(totals[0], "total_visits"); err != nil {
				return nil, err
			}
			if r.UniqueVisitors, err = long(totals[0], "unique_visitors"); err != nil {
				return nil, err
			}
			if s.trackBots {
				if r.BotVisits, err = long(totals[0], "bot_visits"); err != nil {
					return nil, err
				}
			}
		}
		bucket := "toStartOfDay(visited_at)"
		switch q.Interval {
		case "hour":
			bucket = "toStartOfHour(visited_at)"
		case "week":
			bucket = "toStartOfWeek(visited_at)"
		case "month":
			bucket = "toStartOfMonth(visited_at)"
		}
		body, err = s.execute("SELECT formatDateTime("+bucket+", '%FT%TZ', 'UTC') AS bucket, "+
			"count() AS visits, uniqExact(ip_hash) AS unique_visitors FROM "+s.fullTable()+where+
			" GROUP BY bucket ORDER BY bucket FORMAT JSONEachRow", "")
		if err != nil {
			return nil, err
		}
		series, err := rows(body)
		if err != nil {
			return nil, err
		}
		for _, row := range series {
			p := SeriesPoint{Bucket: text(row, "bucket")}
			if p.Visits, err = long(row, "visits"); err != nil {
				return nil, err
			}
			if p.UniqueVisitors, err = long(row, "unique_visitors"); err != nil {
				return nil, err
			}
			r.Series = append(r.Series, p)
		}
	}
	if q.IncludeBreakdown {
		body, err := s.execute("SELECT toString("+q.GroupBy+") AS value, count() AS visits, "+
			"uniqExact(ip_hash) AS unique_visitors FROM "+s.fullTable()+where+
			" GROUP BY value ORDER BY visits DESC LIMIT 25 FORMAT JSONEachRow", "")
		if err != nil {
			return nil, err
		}
		list, err := rows(body)
		if err != nil {
			return nil, err
		}
		for _, row := range list {
			p := BreakdownPoint{Value: text(row, "value")}
			if p.Visits, err = long(row, "visits"); err != nil {
				return nil, err
			}
			if p.UniqueVisitors, err = long(row, "unique_visitors"); err != nil {
				return nil, err
			}
			r.Breakdown = append(r.Breakdown, p)
		}
	}
	return r, nil
}
