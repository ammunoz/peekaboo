package feedback

import (
	"math"
	"strconv"

	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

// Bucket is one answer bucket for a feedback question. The slice index is the
// value used by answer filters.
type Bucket struct {
	Label string
	Lo    float64
	Hi    float64
	Last  bool
	Text  string
}

// Buckets returns the deterministic buckets for a question. String questions
// have no buckets.
func Buckets(q manifest.FeedbackQuestion) []Bucket {
	switch q.Type {
	case manifest.TypeBool:
		return []Bucket{
			{Label: "No", Lo: 0, Hi: 1},
			{Label: "Yes", Lo: 1, Hi: 1, Last: true},
		}
	case manifest.TypeEnum:
		out := make([]Bucket, 0, len(q.Values))
		for _, v := range q.Values {
			out = append(out, Bucket{Label: v, Text: v})
		}
		return out
	case manifest.TypeInt:
		if q.Min == nil || q.Max == nil || *q.Max < *q.Min {
			return nil
		}
		minV, maxV := *q.Min, *q.Max
		span := maxV - minV + 1
		if span <= 11 {
			out := make([]Bucket, 0, span)
			for v := minV; v <= maxV; v++ {
				if v == maxV {
					out = append(out, Bucket{Label: strconv.FormatInt(v, 10), Lo: float64(v), Hi: float64(v), Last: true})
				} else {
					out = append(out, Bucket{Label: strconv.FormatInt(v, 10), Lo: float64(v), Hi: float64(v + 1)})
				}
			}
			return out
		}
		width := (span + 9) / 10
		count := (span + width - 1) / width
		if count > 10 {
			count = 10
		}
		out := make([]Bucket, 0, count)
		for i := int64(0); i < count; i++ {
			lo := minV + i*width
			labelHi := lo + width - 1
			hi := lo + width
			if i == count-1 {
				labelHi = maxV
				hi = maxV
			}
			b := Bucket{Label: strconv.FormatInt(lo, 10) + "–" + strconv.FormatInt(labelHi, 10), Lo: float64(lo), Hi: float64(hi)}
			if i == count-1 {
				b.Last = true
			}
			out = append(out, b)
		}
		return out
	case manifest.TypeFloat:
		if q.Min == nil || q.Max == nil || *q.Max <= *q.Min {
			return nil
		}
		const n = 10
		minV, maxV := float64(*q.Min), float64(*q.Max)
		width := (maxV - minV) / n
		out := make([]Bucket, 0, n)
		for i := 0; i < n; i++ {
			lo := minV + float64(i)*width
			hi := minV + float64(i+1)*width
			b := Bucket{Label: formatFloat(lo) + "–" + formatFloat(hi), Lo: lo, Hi: hi}
			if i == n-1 {
				hi = maxV
				b.Hi = maxV
				b.Last = true
			}
			out = append(out, b)
		}
		return out
	default:
		return nil
	}
}

func formatFloat(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// BucketOf returns the bucket index for an answer, or -1 when the answer is
// absent, string-valued, or outside the question's buckets.
func BucketOf(q manifest.FeedbackQuestion, a store.FeedbackAnswer) int {
	if q.Type == manifest.TypeString {
		return -1
	}
	bs := Buckets(q)
	if len(bs) == 0 {
		return -1
	}
	if q.Type == manifest.TypeEnum {
		if a.Text == nil {
			return -1
		}
		for i, b := range bs {
			if *a.Text == b.Text {
				return i
			}
		}
		return -1
	}
	if a.Num == nil {
		return -1
	}
	v := *a.Num
	for i, b := range bs {
		if v >= b.Lo && (v < b.Hi || (b.Last && v == b.Hi)) {
			return i
		}
	}
	return -1
}
