// Package aggregate implements Peekaboo's mergeable log-bucket histograms,
// dirty-tuple rollup worker and retention purge.
package aggregate

import (
	"math"
	"sort"
)

// Bucket is one histogram bucket row.
type Bucket struct {
	Bucket int64
	N      int64
	Sum    float64
	MinV   float64
	MaxV   float64
}

// BucketFor returns the log bucket number for v. Bucket numbers sort like
// values: negative values get negative buckets, zero is bucket 0, and integers
// below 32 get their own bucket. Relative bucket width is at most 6.25%.
func BucketFor(v float64) int64 {
	if v == 0 || math.IsNaN(v) {
		return 0
	}
	m, e := math.Frexp(math.Abs(v))
	sub := int((m - 0.5) * 32)
	if sub < 0 {
		sub = 0
	}
	if sub > 15 {
		sub = 15
	}
	idx := int64((e+1100)*16 + sub + 1)
	if v > 0 {
		return idx
	}
	return -idx
}

// AddToHist adds one observation to a histogram keyed by bucket number.
func AddToHist(hist map[int64]*Bucket, v float64) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return
	}
	b := BucketFor(v)
	row, ok := hist[b]
	if !ok {
		row = &Bucket{Bucket: b, MinV: v, MaxV: v}
		hist[b] = row
	}
	row.N++
	row.Sum += v
	if v < row.MinV {
		row.MinV = v
	}
	if v > row.MaxV {
		row.MaxV = v
	}
}

// MergeHist merges every bucket of src into dst. Merging histograms from
// separate days/servers/releases equals a single pass over all observations.
func MergeHist(dst, src map[int64]*Bucket) {
	for k, sb := range src {
		db, ok := dst[k]
		if !ok {
			cp := *sb
			dst[k] = &cp
			continue
		}
		db.N += sb.N
		db.Sum += sb.Sum
		if sb.MinV < db.MinV {
			db.MinV = sb.MinV
		}
		if sb.MaxV > db.MaxV {
			db.MaxV = sb.MaxV
		}
	}
}

// SortedBuckets returns a copy of a bucket map ordered by bucket number.
func SortedBuckets(hist map[int64]*Bucket) []Bucket {
	out := make([]Bucket, 0, len(hist))
	for _, b := range hist {
		out = append(out, *b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Bucket < out[j].Bucket })
	return out
}

// QuantileFromHist estimates quantile q (0..1) from histogram buckets. It
// walks buckets in value order and interpolates linearly between the min and
// max observed value of the bucket containing the rank; the result is exact
// when that bucket's min equals its max (all small-integer data).
func QuantileFromHist(buckets []Bucket, q float64) (float64, bool) {
	if len(buckets) == 0 {
		return 0, false
	}
	sorted := append([]Bucket(nil), buckets...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Bucket < sorted[j].Bucket })
	var total int64
	for _, b := range sorted {
		total += b.N
	}
	if total <= 0 {
		return 0, false
	}
	if q < 0 {
		q = 0
	}
	if q > 1 {
		q = 1
	}
	target := q * float64(total-1)
	var before int64
	for _, b := range sorted {
		if b.N <= 0 {
			continue
		}
		if target < float64(before+b.N) {
			if b.MinV == b.MaxV || b.N <= 1 {
				return b.MinV, true
			}
			frac := (target - float64(before) + 0.5) / float64(b.N)
			if frac < 0 {
				frac = 0
			}
			if frac > 1 {
				frac = 1
			}
			return b.MinV + (b.MaxV-b.MinV)*frac, true
		}
		before += b.N
	}
	last := sorted[len(sorted)-1]
	return last.MaxV, true
}

// HistStats returns n, sum, min and max of a bucket set.
func HistStats(buckets []Bucket) (n int64, sum, minV, maxV float64, ok bool) {
	for i, b := range buckets {
		if b.N <= 0 {
			continue
		}
		if !ok {
			minV, maxV = b.MinV, b.MaxV
			ok = true
		} else {
			if b.MinV < minV {
				minV = b.MinV
			}
			if b.MaxV > maxV {
				maxV = b.MaxV
			}
		}
		n += b.N
		sum += b.Sum
		_ = i
	}
	return
}
