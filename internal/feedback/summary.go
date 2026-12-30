package feedback

import (
	"math"
	"sort"

	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

// Row is one response as needed for summary calculations.
type Row struct {
	ID         int64
	OccurredAt int64
	Activity   string
	Release    string
	Platform   string
	HasComment bool
	Reviewed   bool
	Answers    map[string]store.FeedbackAnswer
}

// AnswerFilter maps a question key to a bucket index.
type AnswerFilter map[string]int

// TrendSpec describes the trend window and step.
type TrendSpec struct {
	From        int64
	To          int64
	StepDays    int
	HasPrevious bool
}

// Summary is the row-derived part of the feedback summary response.
type Summary struct {
	KPIs      KPIs              `json:"kpis"`
	Trend     *Trend            `json:"trend"`
	Breakdown *Breakdown        `json:"breakdown"`
	Questions []QuestionSummary `json:"questions"`
}

// KPIs holds the row-based summary counters.
type KPIs struct {
	Responses           int       `json:"responses"`
	ResponsesUnfiltered int       `json:"responses_unfiltered"`
	Headline            *Headline `json:"headline"`
	Comments            int       `json:"comments"`
	ToReview            int       `json:"to_review"`
}

// Headline is the summary of the form's headline question.
type Headline struct {
	Key   string   `json:"key"`
	Mean  *float64 `json:"mean"`
	N     int      `json:"n"`
	Min   *int64   `json:"min"`
	Max   *int64   `json:"max"`
	Delta *float64 `json:"delta"`
}

// Trend is the headline average over time.
type Trend struct {
	StepDays int          `json:"step_days"`
	Points   []TrendPoint `json:"points"`
}

// TrendPoint is one trend bucket. Mean is null when N is zero.
type TrendPoint struct {
	From int64    `json:"from"`
	To   int64    `json:"to"`
	N    int      `json:"n"`
	Mean *float64 `json:"mean"`
}

// Breakdown groups the headline average by context field.
type Breakdown struct {
	Activity []BreakdownRow `json:"activity"`
	Release  []BreakdownRow `json:"release"`
	Platform []BreakdownRow `json:"platform"`
}

// BreakdownRow is one breakdown group.
type BreakdownRow struct {
	Key   string   `json:"key"`
	Label string   `json:"label"`
	N     int      `json:"n"`
	Mean  *float64 `json:"mean"`
}

// QuestionSummary is the distribution of one question.
type QuestionSummary struct {
	Key      string        `json:"key"`
	Type     string        `json:"type"`
	Label    string        `json:"label"`
	Answered int           `json:"answered"`
	Skipped  int           `json:"skipped"`
	Mean     *float64      `json:"mean,omitempty"`
	Median   *float64      `json:"median,omitempty"`
	P10      *float64      `json:"p10,omitempty"`
	P90      *float64      `json:"p90,omitempty"`
	YesPct   *float64      `json:"yes_pct,omitempty"`
	Buckets  []BucketCount `json:"buckets,omitempty"`
}

// BucketCount is the number of answers in one bucket.
type BucketCount struct {
	I     int    `json:"i"`
	Label string `json:"label"`
	N     int    `json:"n"`
}

// Match reports whether a row matches every answer filter except one key.
func Match(form *manifest.FeedbackForm, r Row, f AnswerFilter, except string) bool {
	if form == nil {
		return false
	}
	for key, bucket := range f {
		if key == except {
			continue
		}
		var q *manifest.FeedbackQuestion
		for i := range form.Questions {
			if form.Questions[i].Key == key {
				q = &form.Questions[i]
				break
			}
		}
		if q == nil {
			return false
		}
		a, ok := r.Answers[key]
		if !ok {
			return false
		}
		if BucketOf(*q, a) != bucket {
			return false
		}
	}
	return true
}

// StepDays returns the trend step size for a range in days: 1, 3 or 7.
func StepDays(rangeDays float64) int {
	if rangeDays <= 14 {
		return 1
	}
	if rangeDays <= 45 {
		return 3
	}
	return 7
}

// Summarize computes the row-based feedback summary.
func Summarize(form *manifest.FeedbackForm, current, previous []Row, f AnswerFilter, spec TrendSpec) Summary {
	out := Summary{Questions: make([]QuestionSummary, 0)}
	if form == nil {
		return out
	}
	var matched []Row
	for _, r := range current {
		if Match(form, r, f, "") {
			matched = append(matched, r)
		}
	}
	out.KPIs.Responses = len(matched)
	out.KPIs.ResponsesUnfiltered = len(current)
	for _, r := range matched {
		if r.HasComment {
			out.KPIs.Comments++
			if !r.Reviewed {
				out.KPIs.ToReview++
			}
		}
	}

	headlineQ := findHeadline(form)
	if headlineQ != nil {
		curVals := numericValues(headlineQ, matched)
		h := &Headline{Key: headlineQ.Key, N: len(curVals)}
		if headlineQ.Min != nil {
			v := *headlineQ.Min
			h.Min = &v
		}
		if headlineQ.Max != nil {
			v := *headlineQ.Max
			h.Max = &v
		}
		if len(curVals) > 0 {
			m := round2(mean(curVals))
			h.Mean = &m
		}
		if spec.HasPrevious && len(curVals) >= 30 {
			var prevMatched []Row
			for _, r := range previous {
				if Match(form, r, f, "") {
					prevMatched = append(prevMatched, r)
				}
			}
			prevVals := numericValues(headlineQ, prevMatched)
			if len(prevVals) >= 30 {
				d := round2(mean(curVals) - mean(prevVals))
				h.Delta = &d
			}
		}
		out.KPIs.Headline = h

		trendFrom := spec.From
		if trendFrom == 0 && len(current) > 0 {
			trendFrom = current[0].OccurredAt
			for _, r := range current[1:] {
				if r.OccurredAt < trendFrom {
					trendFrom = r.OccurredAt
				}
			}
		}
		step := spec.StepDays
		if step <= 0 {
			step = StepDays(float64(spec.To-trendFrom) / float64(24*60*60*1000))
		}
		if step <= 0 {
			step = 1
		}
		tr := &Trend{StepDays: step, Points: make([]TrendPoint, 0)}
		const dayMS = int64(24 * 60 * 60 * 1000)
		stepMS := int64(step) * dayMS
		if trendFrom != 0 && spec.To > trendFrom && stepMS > 0 {
			for from := trendFrom; from < spec.To; from += stepMS {
				to := from + stepMS
				if to > spec.To {
					to = spec.To
				}
				var vals []float64
				for _, r := range matched {
					if r.OccurredAt >= from && r.OccurredAt < to {
						if v, ok := numericAnswer(headlineQ, r); ok {
							vals = append(vals, v)
						}
					}
				}
				p := TrendPoint{From: from, To: to, N: len(vals)}
				if len(vals) > 0 {
					m := round2(mean(vals))
					p.Mean = &m
				}
				tr.Points = append(tr.Points, p)
			}
		}
		out.Trend = tr

		out.Breakdown = &Breakdown{
			Activity: breakdownRows(headlineQ, matched, func(r Row) string { return r.Activity }),
			Release:  breakdownRows(headlineQ, matched, func(r Row) string { return r.Release }),
			Platform: breakdownRows(headlineQ, matched, func(r Row) string { return r.Platform }),
		}
	}

	for _, q := range form.Questions {
		qs := QuestionSummary{Key: q.Key, Type: q.Type, Label: q.Label}
		var base []Row
		for _, r := range current {
			if Match(form, r, f, q.Key) {
				base = append(base, r)
			}
		}
		switch q.Type {
		case manifest.TypeString:
			for _, r := range base {
				if _, ok := answerValue(q, r); ok {
					qs.Answered++
				}
			}
			qs.Skipped = len(base) - qs.Answered
		case manifest.TypeInt:
			var vals []float64
			buckets := Buckets(q)
			counts := make([]int, len(buckets))
			for _, r := range base {
				a, ok := r.Answers[q.Key]
				if !ok || a.Num == nil {
					continue
				}
				qs.Answered++
				vals = append(vals, *a.Num)
				if idx := BucketOf(q, a); idx >= 0 && idx < len(counts) {
					counts[idx]++
				}
			}
			qs.Skipped = len(base) - qs.Answered
			if len(vals) > 0 {
				m := round2(mean(vals))
				qs.Mean = &m
			}
			qs.Buckets = bucketCounts(buckets, counts)
		case manifest.TypeFloat:
			var vals []float64
			buckets := Buckets(q)
			counts := make([]int, len(buckets))
			for _, r := range base {
				a, ok := r.Answers[q.Key]
				if !ok || a.Num == nil {
					continue
				}
				qs.Answered++
				vals = append(vals, *a.Num)
				if idx := BucketOf(q, a); idx >= 0 && idx < len(counts) {
					counts[idx]++
				}
			}
			qs.Skipped = len(base) - qs.Answered
			if len(vals) > 0 {
				sort.Float64s(vals)
				if v, ok := quantileSorted(vals, 0.5); ok {
					v = round2(v)
					qs.Median = &v
				}
				if v, ok := quantileSorted(vals, 0.1); ok {
					v = round2(v)
					qs.P10 = &v
				}
				if v, ok := quantileSorted(vals, 0.9); ok {
					v = round2(v)
					qs.P90 = &v
				}
			}
			qs.Buckets = bucketCounts(buckets, counts)
		case manifest.TypeBool:
			buckets := Buckets(q)
			counts := make([]int, len(buckets))
			yes := 0
			for _, r := range base {
				a, ok := r.Answers[q.Key]
				if !ok || a.Num == nil {
					continue
				}
				qs.Answered++
				if *a.Num != 0 {
					yes++
				}
				if idx := BucketOf(q, a); idx >= 0 && idx < len(counts) {
					counts[idx]++
				}
			}
			qs.Skipped = len(base) - qs.Answered
			if qs.Answered > 0 {
				p := round2(float64(yes) * 100 / float64(qs.Answered))
				qs.YesPct = &p
			}
			qs.Buckets = bucketCounts(buckets, counts)
		case manifest.TypeEnum:
			buckets := Buckets(q)
			counts := make([]int, len(buckets))
			for _, r := range base {
				a, ok := r.Answers[q.Key]
				if !ok || a.Text == nil {
					continue
				}
				qs.Answered++
				if idx := BucketOf(q, a); idx >= 0 && idx < len(counts) {
					counts[idx]++
				}
			}
			qs.Skipped = len(base) - qs.Answered
			qs.Buckets = bucketCounts(buckets, counts)
		}
		out.Questions = append(out.Questions, qs)
	}
	return out
}

func findHeadline(form *manifest.FeedbackForm) *manifest.FeedbackQuestion {
	if form == nil || form.Headline == "" {
		return nil
	}
	for i := range form.Questions {
		q := &form.Questions[i]
		if q.Key == form.Headline && (q.Type == manifest.TypeInt || q.Type == manifest.TypeFloat) {
			return q
		}
	}
	return nil
}

func numericAnswer(q *manifest.FeedbackQuestion, r Row) (float64, bool) {
	a, ok := r.Answers[q.Key]
	if !ok || a.Num == nil {
		return 0, false
	}
	return *a.Num, true
}

func numericValues(q *manifest.FeedbackQuestion, rows []Row) []float64 {
	var out []float64
	for _, r := range rows {
		if v, ok := numericAnswer(q, r); ok {
			out = append(out, v)
		}
	}
	return out
}

func answerValue(q manifest.FeedbackQuestion, r Row) (any, bool) {
	a, ok := r.Answers[q.Key]
	if !ok {
		return nil, false
	}
	switch q.Type {
	case manifest.TypeEnum, manifest.TypeString:
		if a.Text == nil {
			return nil, false
		}
		return *a.Text, true
	default:
		if a.Num == nil {
			return nil, false
		}
		return *a.Num, true
	}
}

func breakdownRows(q *manifest.FeedbackQuestion, rows []Row, keyOf func(Row) string) []BreakdownRow {
	type group struct {
		n    int
		vals []float64
	}
	groups := map[string]*group{}
	for _, r := range rows {
		v, ok := numericAnswer(q, r)
		if !ok {
			continue
		}
		k := keyOf(r)
		if k == "" {
			continue
		}
		g := groups[k]
		if g == nil {
			g = &group{}
			groups[k] = g
		}
		g.n++
		g.vals = append(g.vals, v)
	}
	out := make([]BreakdownRow, 0, len(groups))
	for k, g := range groups {
		row := BreakdownRow{Key: k, N: g.n}
		if g.n > 0 {
			m := round2(mean(g.vals))
			row.Mean = &m
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N > out[j].N
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func bucketCounts(buckets []Bucket, counts []int) []BucketCount {
	out := make([]BucketCount, 0, len(buckets))
	for i, b := range buckets {
		n := 0
		if i < len(counts) {
			n = counts[i]
		}
		out = append(out, BucketCount{I: i, Label: b.Label, N: n})
	}
	return out
}

func mean(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	return sum / float64(len(vals))
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

// quantileSorted computes q (0..1) on an already sorted slice using linear
// interpolation between neighbouring ranks.
func quantileSorted(sorted []float64, q float64) (float64, bool) {
	n := len(sorted)
	if n == 0 {
		return 0, false
	}
	if q < 0 {
		q = 0
	}
	if q > 1 {
		q = 1
	}
	pos := q * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo < 0 {
		lo = 0
	}
	if hi >= n {
		hi = n - 1
	}
	if lo == hi {
		return sorted[lo], true
	}
	frac := pos - float64(lo)
	return sorted[lo] + (sorted[hi]-sorted[lo])*frac, true
}
