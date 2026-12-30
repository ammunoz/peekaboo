package feedback

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

func i64(v int64) *int64 { return &v }
func intp(v int) *int    { return &v }

func testForm() *manifest.FeedbackForm {
	return &manifest.FeedbackForm{
		ID:       "post_match",
		Version:  1,
		Headline: "fun",
		Questions: []manifest.FeedbackQuestion{
			{Key: "fun", Type: manifest.TypeInt, Min: i64(1), Max: i64(5)},
			{Key: "length", Type: manifest.TypeEnum, Values: []string{"Too short", "About right", "Too long"}},
			{Key: "again", Type: manifest.TypeBool},
			{Key: "fair", Type: manifest.TypeFloat, Min: i64(0), Max: i64(10)},
			{Key: "comment", Type: manifest.TypeString, MaxLen: intp(1000)},
		},
	}
}

func rawMap(t *testing.T, m map[string]any) map[string]json.RawMessage {
	t.Helper()
	out := map[string]json.RawMessage{}
	for k, v := range m {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = b
	}
	return out
}

func TestValidateAllTypesAndOrder(t *testing.T) {
	form := testForm()
	in := rawMap(t, map[string]any{
		"comment": "  Great game!  ",
		"fair":    7.5,
		"again":   true,
		"length":  "About right",
		"fun":     4.0,
	})
	out, hasComment, code := Validate(form, in)
	if code != "" {
		t.Fatalf("code = %q", code)
	}
	if !hasComment {
		t.Fatal("hasComment = false")
	}
	if len(out) != 5 {
		t.Fatalf("len(out) = %d", len(out))
	}
	wantKeys := []string{"fun", "length", "again", "fair", "comment"}
	for i, k := range wantKeys {
		if out[i].Key != k {
			t.Fatalf("out[%d].Key = %q, want %q", i, out[i].Key, k)
		}
	}
	if out[0].Num == nil || *out[0].Num != 4 {
		t.Fatalf("fun = %+v", out[0])
	}
	if out[1].Text == nil || *out[1].Text != "About right" {
		t.Fatalf("length = %+v", out[1])
	}
	if out[2].Num == nil || *out[2].Num != 1 {
		t.Fatalf("again = %+v", out[2])
	}
	if out[3].Num == nil || *out[3].Num != 7.5 {
		t.Fatalf("fair = %+v", out[3])
	}
	if out[4].Text == nil || *out[4].Text != "Great game!" {
		t.Fatalf("comment = %+v", out[4])
	}
}

func TestValidateErrors(t *testing.T) {
	form := testForm()
	cases := []struct {
		name string
		in   map[string]any
		code string
	}{
		{"unknown", map[string]any{"nope": 1, "fun": 3}, "undeclared_question"},
		{"unknown null", map[string]any{"nope": nil, "fun": 3}, "undeclared_question"},
		{"all null", map[string]any{"fun": nil, "comment": nil}, "no_answers"},
		{"blank string", map[string]any{"comment": " \n\t ", "fun": nil}, "no_answers"},
		{"bool number", map[string]any{"again": 1}, "bad_type"},
		{"bool string", map[string]any{"again": "true"}, "bad_type"},
		{"int fraction", map[string]any{"fun": 4.5}, "bad_type"},
		{"int string", map[string]any{"fun": "4"}, "bad_type"},
		{"float int accepted", map[string]any{"fair": 3}, ""},
		{"int whole float", map[string]any{"fun": 4.0}, ""},
		{"int low", map[string]any{"fun": 0}, "out_of_range"},
		{"int high", map[string]any{"fun": 6}, "out_of_range"},
		{"float high", map[string]any{"fair": 10.1}, "out_of_range"},
		{"enum wrong value", map[string]any{"length": "too long"}, "bad_type"},
		{"enum not string", map[string]any{"length": 1}, "bad_type"},
		{"string number", map[string]any{"comment": 12}, "bad_type"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, code := Validate(form, rawMap(t, tc.in))
			if code != tc.code {
				t.Fatalf("code = %q, want %q", code, tc.code)
			}
		})
	}
}

func TestValidateStringRules(t *testing.T) {
	form := &manifest.FeedbackForm{
		ID: "f", Version: 1,
		Questions: []manifest.FeedbackQuestion{
			{Key: "a", Type: manifest.TypeString, MaxLen: intp(4)},
		},
	}
	// Runes, not bytes: four four-byte emoji fit a max_len of 4.
	out, _, code := Validate(form, map[string]json.RawMessage{"a": json.RawMessage(`"😀😀😀😀"`)})
	if code != "" || len(out) != 1 || *out[0].Text != "😀😀😀😀" {
		t.Fatalf("emoji: out=%+v code=%q", out, code)
	}
	_, _, code = Validate(form, map[string]json.RawMessage{"a": json.RawMessage(`"😀😀😀😀😀"`)})
	if code != "string_too_long" {
		t.Fatalf("emoji too long: code=%q", code)
	}
	// Control characters except newline and tab are removed before trimming.
	raw := map[string]json.RawMessage{"a": json.RawMessage(`"  x\u0000\r\n\ty\u007f  "`)}
	out, hasComment, code := Validate(form, raw)
	if code != "" || !hasComment {
		t.Fatalf("controls: code=%q hasComment=%v", code, hasComment)
	}
	if *out[0].Text != "x\n\ty" {
		t.Fatalf("text = %q", *out[0].Text)
	}
	// Invalid UTF-8 is rejected.
	bad := map[string]json.RawMessage{"a": json.RawMessage(append(append([]byte{'"'}, 0xff), '"'))}
	_, _, code = Validate(form, bad)
	if code != "bad_type" {
		t.Fatalf("invalid UTF-8 code = %q", code)
	}
	// A comment-only string answer sets hasComment.
	if !strings.HasPrefix(*out[0].Text, "x") {
		t.Fatal("unexpected text")
	}
}

func TestValidateNoAnswerForNullAndMissing(t *testing.T) {
	form := testForm()
	out, hasComment, code := Validate(form, rawMap(t, map[string]any{"fun": nil, "again": true}))
	if code != "" || len(out) != 1 || out[0].Key != "again" || hasComment {
		t.Fatalf("out=%+v hasComment=%v code=%q", out, hasComment, code)
	}
	_, _, code = Validate(form, nil)
	if code != "no_answers" {
		t.Fatalf("nil code = %q", code)
	}
}

func TestAnonymizeFloorsAndClears(t *testing.T) {
	round := 3
	c := &store.FeedbackContext{
		GameID: "g", ServerID: "s", RecordID: "r", FormID: "f", FormVersion: 2,
		Source: "client", RunID: "run", InstallID: "inst", PlayerRef: "p",
		RoomID: "room", MatchID: "match", Round: &round,
		Activity: "act", Release: "1.0", Platform: "web", PromptID: "prompt",
		OccurredAt: 1798521784609, ReceivedAt: 3600000 + 59999,
	}
	Anonymize(c)
	if c.RunID != "" || c.InstallID != "" || c.PlayerRef != "" || c.RoomID != "" || c.MatchID != "" || c.Round != nil {
		t.Fatalf("identity fields not cleared: %+v", c)
	}
	if c.GameID != "g" || c.ServerID != "s" || c.RecordID != "r" || c.FormID != "f" || c.FormVersion != 2 ||
		c.Source != "client" || c.Activity != "act" || c.Release != "1.0" || c.Platform != "web" || c.PromptID != "prompt" {
		t.Fatalf("kept fields changed: %+v", c)
	}
	if c.OccurredAt != 1798520400000 {
		t.Fatalf("OccurredAt = %d", c.OccurredAt)
	}
	if c.ReceivedAt != 3600000 {
		t.Fatalf("ReceivedAt = %d", c.ReceivedAt)
	}
}

func TestParseForm(t *testing.T) {
	form := testForm()
	def, _, err := manifest.FeedbackDefinition(*form)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseForm(def)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != form.ID || got.Version != form.Version || len(got.Questions) != len(form.Questions) {
		t.Fatalf("got %+v", got)
	}
	if _, err := ParseForm("{"); err == nil {
		t.Fatal("expected parse error")
	}
}
