// Package feedback validates and summarises player feedback forms.
package feedback

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

// ParseForm decodes a stored feedback form definition.
func ParseForm(definition string) (*manifest.FeedbackForm, error) {
	var f manifest.FeedbackForm
	if err := json.Unmarshal([]byte(definition), &f); err != nil {
		return nil, fmt.Errorf("feedback: parse form definition: %w", err)
	}
	return &f, nil
}

// Validate checks raw answers against a form definition. It returns the answers
// in question order, whether any comment text remains, and a rejection code.
func Validate(form *manifest.FeedbackForm, answers map[string]json.RawMessage) (out []store.FeedbackAnswer, hasComment bool, code string) {
	if form == nil {
		return nil, false, "undeclared_form"
	}
	byKey := make(map[string]bool, len(form.Questions))
	for _, q := range form.Questions {
		byKey[q.Key] = true
	}
	keys := make([]string, 0, len(answers))
	for k := range answers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !byKey[k] {
			return nil, false, "undeclared_question"
		}
	}

	for _, q := range form.Questions {
		raw, ok := answers[q.Key]
		if !ok {
			continue
		}
		raw = bytes.TrimSpace(raw)
		if bytes.Equal(raw, []byte("null")) {
			continue
		}
		switch q.Type {
		case manifest.TypeBool:
			var b bool
			if !bytes.Equal(raw, []byte("true")) && !bytes.Equal(raw, []byte("false")) {
				return nil, false, "bad_type"
			}
			b = bytes.Equal(raw, []byte("true"))
			n := 0.0
			if b {
				n = 1
			}
			v := n
			out = append(out, store.FeedbackAnswer{Key: q.Key, Num: &v})
		case manifest.TypeInt:
			f, ok := parseJSONNumber(raw)
			if !ok {
				return nil, false, "bad_type"
			}
			if f != math.Trunc(f) {
				return nil, false, "bad_type"
			}
			if !finiteInRange(f, q) {
				return nil, false, "out_of_range"
			}
			v := f
			out = append(out, store.FeedbackAnswer{Key: q.Key, Num: &v})
		case manifest.TypeFloat:
			f, ok := parseJSONNumber(raw)
			if !ok {
				return nil, false, "bad_type"
			}
			if !finiteInRange(f, q) {
				return nil, false, "out_of_range"
			}
			v := f
			out = append(out, store.FeedbackAnswer{Key: q.Key, Num: &v})
		case manifest.TypeEnum:
			s, ok := parseJSONString(raw)
			if !ok {
				return nil, false, "bad_type"
			}
			matched := false
			for _, val := range q.Values {
				if s == val {
					matched = true
					break
				}
			}
			if !matched {
				return nil, false, "bad_type"
			}
			v := s
			out = append(out, store.FeedbackAnswer{Key: q.Key, Text: &v})
		case manifest.TypeString:
			s, ok := parseJSONString(raw)
			if !ok || !utf8.Valid(raw) || !utf8.ValidString(s) {
				return nil, false, "bad_type"
			}
			var b strings.Builder
			for _, r := range s {
				if unicode.IsControl(r) && r != '\n' && r != '\t' {
					continue
				}
				b.WriteRune(r)
			}
			s = strings.TrimSpace(b.String())
			if s == "" {
				continue
			}
			if q.MaxLen != nil && utf8.RuneCountInString(s) > *q.MaxLen {
				return nil, false, "string_too_long"
			}
			v := s
			out = append(out, store.FeedbackAnswer{Key: q.Key, Text: &v})
			hasComment = true
		default:
			return nil, false, "bad_type"
		}
	}
	if len(out) == 0 {
		return nil, false, "no_answers"
	}
	return out, hasComment, ""
}

func parseJSONNumber(raw []byte) (float64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	if raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
		return 0, false
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return 0, false
	}
	num, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := strconv.ParseFloat(num.String(), 64)
	if err != nil && !math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func parseJSONString(raw []byte) (string, bool) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

func finiteInRange(f float64, q manifest.FeedbackQuestion) bool {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return false
	}
	if q.Min == nil || q.Max == nil {
		return false
	}
	return f >= float64(*q.Min) && f <= float64(*q.Max)
}

// Anonymize removes identifying context from a feedback response or prompt and
// floors its timestamps to the hour.
func Anonymize(c *store.FeedbackContext) {
	if c == nil {
		return
	}
	c.RunID = ""
	c.InstallID = ""
	c.PlayerRef = ""
	c.RoomID = ""
	c.MatchID = ""
	c.Round = nil
	const hourMS = int64(60 * 60 * 1000)
	c.OccurredAt = floorDiv(c.OccurredAt, hourMS) * hourMS
	c.ReceivedAt = floorDiv(c.ReceivedAt, hourMS) * hourMS
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}
