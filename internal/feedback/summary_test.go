package feedback

import (
	"math"
	"testing"

	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

const dayMS = int64(24 * 60 * 60 * 1000)

func row(id, at int64, fun int, answers ...store.FeedbackAnswer) Row {
	m := map[string]store.FeedbackAnswer{}
	for _, a := range answers {
		m[a.Key] = a
	}
	return Row{ID: id, OccurredAt: at, Answers: m}
}

func approx(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %v", name, want)
	}
	if math.Abs(*got-want) > 1e-9 {
		t.Fatalf("%s = %v, want %v", name, *got, want)
	}
}

func findQuestion(t *testing.T, s Summary, key string) QuestionSummary {
	t.Helper()
	for _, q := range s.Questions {
		if q.Key == key {
			return q
		}
	}
	t.Fatalf("question %q not found", key)
	return QuestionSummary{}
}

func TestSummarizeCrossFilterExclusion(t *testing.T) {
	form := testForm()
	rows := []Row{
		row(1, 100, 5,
			numAnswer("fun", 5), textAnswer("length", "Too long"), numAnswer("again", 1),
			numAnswer("fair", 8), textAnswer("comment", "hi")),
		row(2, 200, 3,
			numAnswer("fun", 3), textAnswer("length", "About right"), numAnswer("again", 0),
			numAnswer("fair", 4)),
		row(3, 300, 1,
			numAnswer("fun", 1), textAnswer("length", "Too long"), numAnswer("again", 0),
			numAnswer("fair", 2)),
	}
	rows[0].HasComment = true
	rows[0].Reviewed = false
	rows[1].Reviewed = true
	rows[2].Reviewed = true

	sum := Summarize(form, rows, nil, AnswerFilter{"fun": 4}, TrendSpec{From: 1, To: 2})
	if sum.KPIs.Responses != 1 || sum.KPIs.ResponsesUnfiltered != 3 {
		t.Fatalf("kpis = %+v", sum.KPIs)
	}
	if sum.KPIs.Comments != 1 || sum.KPIs.ToReview != 1 {
		t.Fatalf("comment kpis = %+v", sum.KPIs)
	}

	// The fun distribution ignores its own filter and sees all three rows.
	fun := findQuestion(t, sum, "fun")
	if fun.Answered != 3 || fun.Skipped != 0 {
		t.Fatalf("fun answered/skipped = %d/%d", fun.Answered, fun.Skipped)
	}
	approx(t, "fun mean", fun.Mean, 3)
	if len(fun.Buckets) != 5 || fun.Buckets[0].N != 1 || fun.Buckets[2].N != 1 || fun.Buckets[4].N != 1 {
		t.Fatalf("fun buckets = %+v", fun.Buckets)
	}

	// Every other question still sees the fun filter.
	length := findQuestion(t, sum, "length")
	if length.Answered != 1 || length.Skipped != 0 {
		t.Fatalf("length answered/skipped = %d/%d", length.Answered, length.Skipped)
	}
	if length.Buckets[2].N != 1 {
		t.Fatalf("length buckets = %+v", length.Buckets)
	}
	comment := findQuestion(t, sum, "comment")
	if comment.Answered != 1 || comment.Skipped != 0 || comment.Mean != nil || len(comment.Buckets) != 0 {
		t.Fatalf("comment = %+v", comment)
	}
}

func TestSummarizeHeadlineDeltaThresholds(t *testing.T) {
	form := &manifest.FeedbackForm{
		ID: "f", Version: 1, Headline: "fun",
		Questions: []manifest.FeedbackQuestion{{Key: "fun", Type: manifest.TypeInt, Min: i64(1), Max: i64(5)}},
	}
	cur := make([]Row, 30)
	for i := range cur {
		cur[i] = row(int64(i), int64(i), 4, numAnswer("fun", 4))
	}
	prev29 := make([]Row, 29)
	for i := range prev29 {
		prev29[i] = row(int64(100+i), int64(i), 2, numAnswer("fun", 2))
	}
	sum := Summarize(form, cur, prev29, nil, TrendSpec{From: 1, To: 2, StepDays: 1, HasPrevious: true})
	if sum.KPIs.Headline == nil {
		t.Fatal("headline nil")
	}
	if sum.KPIs.Headline.Delta != nil {
		t.Fatalf("delta at 29 previous answers = %v", *sum.KPIs.Headline.Delta)
	}
	prev30 := append(append([]Row{}, prev29...), row(999, 999, 2, numAnswer("fun", 2)))
	sum = Summarize(form, cur, prev30, nil, TrendSpec{From: 1, To: 2, StepDays: 1, HasPrevious: true})
	approx(t, "delta", sum.KPIs.Headline.Delta, 2)
	// Without HasPrevious there is no comparison.
	sum = Summarize(form, cur, prev30, nil, TrendSpec{From: 1, To: 2, StepDays: 1, HasPrevious: false})
	if sum.KPIs.Headline.Delta != nil {
		t.Fatal("delta should be nil without previous period")
	}
}

func TestSummarizeNoHeadline(t *testing.T) {
	form := &manifest.FeedbackForm{
		ID: "f", Version: 1,
		Questions: []manifest.FeedbackQuestion{
			{Key: "length", Type: manifest.TypeEnum, Values: []string{"a", "b"}},
		},
	}
	sum := Summarize(form, []Row{row(1, 10, 0, textAnswer("length", "a"))}, nil, nil, TrendSpec{From: 1, To: 2, StepDays: 1})
	if sum.KPIs.Headline != nil || sum.Trend != nil || sum.Breakdown != nil {
		t.Fatalf("headline/trend/breakdown should be nil: %+v", sum)
	}
	if len(sum.Questions) != 1 || sum.Questions[0].Answered != 1 {
		t.Fatalf("questions = %+v", sum.Questions)
	}
}

func TestSummarizeTrendAndEmptyPoints(t *testing.T) {
	form := &manifest.FeedbackForm{
		ID: "f", Version: 1, Headline: "fun",
		Questions: []manifest.FeedbackQuestion{{Key: "fun", Type: manifest.TypeInt, Min: i64(1), Max: i64(5)}},
	}
	base := 10 * dayMS
	rows := []Row{
		row(1, base+dayMS/2, 4, numAnswer("fun", 4)),
		row(2, base+2*dayMS+dayMS/2, 2, numAnswer("fun", 2)),
	}
	sum := Summarize(form, rows, nil, nil, TrendSpec{From: base, To: base + 3*dayMS, StepDays: 1})
	if sum.Trend == nil || sum.Trend.StepDays != 1 || len(sum.Trend.Points) != 3 {
		t.Fatalf("trend = %+v", sum.Trend)
	}
	p := sum.Trend.Points
	if p[0].From != base || p[0].To != base+dayMS || p[0].N != 1 {
		t.Fatalf("p0 = %+v", p[0])
	}
	approx(t, "p0 mean", p[0].Mean, 4)
	if p[1].N != 0 || p[1].Mean != nil {
		t.Fatalf("empty point = %+v", p[1])
	}
	if p[2].From != base+2*dayMS || p[2].To != base+3*dayMS || p[2].N != 1 {
		t.Fatalf("p2 = %+v", p[2])
	}
	approx(t, "p2 mean", p[2].Mean, 2)
}

func TestSummarizeTrendRangeAllFromOldest(t *testing.T) {
	form := &manifest.FeedbackForm{
		ID: "f", Version: 1, Headline: "fun",
		Questions: []manifest.FeedbackQuestion{{Key: "fun", Type: manifest.TypeInt, Min: i64(1), Max: i64(5)}},
	}
	oldest := 5*dayMS + 3*60*60*1000
	rows := []Row{
		row(1, oldest, 4, numAnswer("fun", 4)),
		row(2, oldest+2*dayMS-2*60*60*1000, 2, numAnswer("fun", 2)),
	}
	sum := Summarize(form, rows, nil, nil, TrendSpec{From: 0, To: 9 * dayMS, StepDays: 1})
	if sum.Trend == nil || len(sum.Trend.Points) == 0 {
		t.Fatalf("trend = %+v", sum.Trend)
	}
	if sum.Trend.Points[0].From != oldest {
		t.Fatalf("first point from = %d, want oldest %d", sum.Trend.Points[0].From, oldest)
	}
	if sum.Trend.Points[0].N != 1 || sum.Trend.Points[1].N != 1 {
		t.Fatalf("points = %+v", sum.Trend.Points[:2])
	}
}

func TestStepDays(t *testing.T) {
	cases := []struct {
		days float64
		want int
	}{
		{1, 1}, {14, 1}, {14.1, 3}, {30, 3}, {45, 3}, {45.1, 7}, {90, 7}, {0, 1},
	}
	for _, tc := range cases {
		if got := StepDays(tc.days); got != tc.want {
			t.Fatalf("StepDays(%v) = %d, want %d", tc.days, got, tc.want)
		}
	}
}

func TestSummarizeBreakdownSorting(t *testing.T) {
	form := &manifest.FeedbackForm{
		ID: "f", Version: 1, Headline: "fun",
		Questions: []manifest.FeedbackQuestion{{Key: "fun", Type: manifest.TypeInt, Min: i64(1), Max: i64(5)}},
	}
	rows := []Row{
		row(1, 1, 0, numAnswer("fun", 5)),
		row(2, 2, 0, numAnswer("fun", 3)),
		row(3, 3, 0, numAnswer("fun", 1)),
		row(4, 4, 0, numAnswer("fun", 3)),
		row(5, 5, 0, numAnswer("fun", 4)),
		row(6, 6, 0),
	}
	rows[0].Activity, rows[1].Activity = "B", "B"
	rows[2].Activity, rows[3].Activity = "C", "C"
	rows[4].Activity, rows[5].Activity = "A", "A"
	sum := Summarize(form, rows, nil, nil, TrendSpec{From: 1, To: 2, StepDays: 1})
	if sum.Breakdown == nil {
		t.Fatal("breakdown nil")
	}
	act := sum.Breakdown.Activity
	if len(act) != 3 {
		t.Fatalf("activity = %+v", act)
	}
	if act[0].Key != "B" || act[1].Key != "C" || act[2].Key != "A" {
		t.Fatalf("order = %+v", act)
	}
	if act[0].N != 2 || act[1].N != 2 || act[2].N != 1 {
		t.Fatalf("counts = %+v", act)
	}
	approx(t, "B mean", act[0].Mean, 4)
	approx(t, "C mean", act[1].Mean, 2)
	approx(t, "A mean", act[2].Mean, 4)
	if len(sum.Breakdown.Release) != 0 || len(sum.Breakdown.Platform) != 0 {
		t.Fatalf("empty breakdowns = %+v", sum.Breakdown)
	}
}

func TestSummarizeQuestionStats(t *testing.T) {
	form := testForm()
	rows := []Row{
		row(1, 1, 0,
			numAnswer("fun", 4), textAnswer("length", "Too short"), numAnswer("again", 1),
			numAnswer("fair", 0), textAnswer("comment", "one")),
		row(2, 2, 0,
			numAnswer("fun", 2), textAnswer("length", "Too long"), numAnswer("again", 0),
			numAnswer("fair", 10)),
		row(3, 3, 0,
			numAnswer("fun", 3), numAnswer("fair", 5)),
	}
	sum := Summarize(form, rows, nil, nil, TrendSpec{From: 1, To: 2, StepDays: 1})

	fair := findQuestion(t, sum, "fair")
	if fair.Answered != 3 || fair.Skipped != 0 {
		t.Fatalf("fair answered/skipped = %d/%d", fair.Answered, fair.Skipped)
	}
	approx(t, "fair median", fair.Median, 5)
	approx(t, "fair p10", fair.P10, 1)
	approx(t, "fair p90", fair.P90, 9)

	again := findQuestion(t, sum, "again")
	if again.Answered != 2 || again.Skipped != 1 {
		t.Fatalf("again answered/skipped = %d/%d", again.Answered, again.Skipped)
	}
	approx(t, "yes_pct", again.YesPct, 50)
	if len(again.Buckets) != 2 || again.Buckets[0].N != 1 || again.Buckets[1].N != 1 {
		t.Fatalf("again buckets = %+v", again.Buckets)
	}

	length := findQuestion(t, sum, "length")
	if length.Answered != 2 || length.Skipped != 1 {
		t.Fatalf("length answered/skipped = %d/%d", length.Answered, length.Skipped)
	}
	if length.Buckets[0].N != 1 || length.Buckets[2].N != 1 {
		t.Fatalf("length buckets = %+v", length.Buckets)
	}

	comment := findQuestion(t, sum, "comment")
	if comment.Answered != 1 || comment.Skipped != 2 {
		t.Fatalf("comment answered/skipped = %d/%d", comment.Answered, comment.Skipped)
	}
}
