package admin

import (
	"sort"
	"sync"
	"time"
)

// Point is one time-series point (Unix ms, value).
type Point struct {
	TS    int64   `json:"ts"`
	Value float64 `json:"value"`
}

const (
	rawWindowMS    = int64(time.Hour / time.Millisecond)
	hourlyWindowMS = int64(24 * time.Hour / time.Millisecond)
	hourMS         = int64(time.Hour / time.Millisecond)
)

type histKey struct {
	game, server, metric string
}

type hourBucket struct {
	sum   float64
	count int64
}

type histSeries struct {
	raw    []Point
	hourly map[int64]*hourBucket
}

// History keeps recent gauge samples in memory: raw points for the last hour
// and hourly averages for the last 24 hours.
type History struct {
	mu      sync.Mutex
	now     func() time.Time
	series  map[histKey]*histSeries
	gameSet map[string]map[string]struct{} // game -> metrics seen
}

// NewHistory creates an empty History.
func NewHistory(now func() time.Time) *History {
	if now == nil {
		now = time.Now
	}
	return &History{
		now:     now,
		series:  map[histKey]*histSeries{},
		gameSet: map[string]map[string]struct{}{},
	}
}

// Record adds one sample for (game, server, metric) at ts (Unix ms).
func (h *History) Record(gameID, serverID, metric string, ts int64, value float64) {
	if gameID == "" || metric == "" {
		return
	}
	if ts <= 0 {
		ts = h.now().UnixMilli()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	key := histKey{gameID, serverID, metric}
	s := h.series[key]
	if s == nil {
		s = &histSeries{hourly: map[int64]*hourBucket{}}
		h.series[key] = s
	}
	s.raw = append(s.raw, Point{TS: ts, Value: value})
	hb := (ts / hourMS) * hourMS
	b := s.hourly[hb]
	if b == nil {
		b = &hourBucket{}
		s.hourly[hb] = b
	}
	b.sum += value
	b.count++
	if h.gameSet[gameID] == nil {
		h.gameSet[gameID] = map[string]struct{}{}
	}
	h.gameSet[gameID][metric] = struct{}{}
	h.pruneLocked()
}

func (h *History) pruneLocked() {
	nowMS := h.now().UnixMilli()
	rawCut := nowMS - rawWindowMS
	hourCut := (nowMS/hourMS)*hourMS - hourlyWindowMS
	for key, s := range h.series {
		if len(s.raw) > 0 {
			i := 0
			for i < len(s.raw) && s.raw[i].TS < rawCut {
				i++
			}
			if i > 0 {
				s.raw = append([]Point(nil), s.raw[i:]...)
			}
		}
		for b := range s.hourly {
			if b < hourCut {
				delete(s.hourly, b)
			}
		}
		if len(s.raw) == 0 && len(s.hourly) == 0 {
			delete(h.series, key)
		}
	}
}

// Metrics returns the gauge metric keys seen for a game, sorted.
func (h *History) Metrics(gameID string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.gameSet[gameID]))
	for m := range h.gameSet[gameID] {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// Query returns gauge points for a metric over the last window. Windows up to
// one hour return raw samples; larger windows return hourly averages. serverID
// "" matches all servers; values at the same timestamp or hour are averaged.
func (h *History) Query(gameID, serverID, metric string, window time.Duration, now time.Time) (points []Point, source string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	nowMS := now.UnixMilli()
	if window <= 0 {
		window = time.Hour
	}
	if window <= time.Hour {
		since := nowMS - int64(window/time.Millisecond)
		byTS := map[int64][]float64{}
		for key, s := range h.series {
			if key.game != gameID || key.metric != metric {
				continue
			}
			if serverID != "" && key.server != serverID {
				continue
			}
			for _, pt := range s.raw {
				if pt.TS < since || pt.TS > nowMS {
					continue
				}
				byTS[pt.TS] = append(byTS[pt.TS], pt.Value)
			}
		}
		out := make([]Point, 0, len(byTS))
		for ts, vals := range byTS {
			out = append(out, Point{TS: ts, Value: avg(vals)})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].TS < out[j].TS })
		return out, "raw"
	}
	since := nowMS - int64(window/time.Millisecond)
	byHour := map[int64][2]float64{} // sum, count
	for key, s := range h.series {
		if key.game != gameID || key.metric != metric {
			continue
		}
		if serverID != "" && key.server != serverID {
			continue
		}
		for hb, b := range s.hourly {
			if hb < since || hb > nowMS {
				continue
			}
			acc := byHour[hb]
			acc[0] += b.sum
			acc[1] += float64(b.count)
			byHour[hb] = acc
		}
	}
	out := make([]Point, 0, len(byHour))
	for hb, acc := range byHour {
		if acc[1] == 0 {
			continue
		}
		out = append(out, Point{TS: hb, Value: acc[0] / acc[1]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TS < out[j].TS })
	return out, "aggregate"
}

func avg(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	return sum / float64(len(vals))
}
