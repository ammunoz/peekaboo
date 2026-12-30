package feedback

import (
	"testing"

	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

func numAnswer(key string, v float64) store.FeedbackAnswer {
	return store.FeedbackAnswer{Key: key, Num: &v}
}

func textAnswer(key, v string) store.FeedbackAnswer {
	return store.FeedbackAnswer{Key: key, Text: &v}
}

func TestBucketsBool(t *testing.T) {
	q := manifest.FeedbackQuestion{Key: "b", Type: manifest.TypeBool}
	bs := Buckets(q)
	if len(bs) != 2 || bs[0].Label != "No" || bs[1].Label != "Yes" {
		t.Fatalf("buckets = %+v", bs)
	}
	if got := BucketOf(q, numAnswer("b", 0)); got != 0 {
		t.Fatalf("0 -> %d", got)
	}
	if got := BucketOf(q, numAnswer("b", 1)); got != 1 {
		t.Fatalf("1 -> %d", got)
	}
	if got := BucketOf(q, numAnswer("b", 2)); got != -1 {
		t.Fatalf("2 -> %d", got)
	}
	if got := BucketOf(q, store.FeedbackAnswer{Key: "b"}); got != -1 {
		t.Fatalf("absent -> %d", got)
	}
}

func TestBucketsIntSingle(t *testing.T) {
	q := manifest.FeedbackQuestion{Key: "n", Type: manifest.TypeInt, Min: i64(1), Max: i64(5)}
	bs := Buckets(q)
	if len(bs) != 5 {
		t.Fatalf("len = %d", len(bs))
	}
	if bs[0].Label != "1" || bs[4].Label != "5" {
		t.Fatalf("labels = %+v", bs)
	}
	for v := 1; v <= 5; v++ {
		if got := BucketOf(q, numAnswer("n", float64(v))); got != v-1 {
			t.Fatalf("%d -> %d", v, got)
		}
	}
	if got := BucketOf(q, numAnswer("n", 0)); got != -1 {
		t.Fatalf("0 -> %d", got)
	}
	if got := BucketOf(q, numAnswer("n", 6)); got != -1 {
		t.Fatalf("6 -> %d", got)
	}
}

func TestBucketsIntGrouped(t *testing.T) {
	q := manifest.FeedbackQuestion{Key: "n", Type: manifest.TypeInt, Min: i64(0), Max: i64(20)}
	bs := Buckets(q)
	if len(bs) > 10 || len(bs) == 0 {
		t.Fatalf("len = %d", len(bs))
	}
	// Span 21, width 3, 7 buckets.
	if len(bs) != 7 {
		t.Fatalf("len = %d, want 7", len(bs))
	}
	if got := BucketOf(q, numAnswer("n", 0)); got != 0 {
		t.Fatalf("0 -> %d", got)
	}
	if got := BucketOf(q, numAnswer("n", 2)); got != 0 {
		t.Fatalf("2 -> %d", got)
	}
	if got := BucketOf(q, numAnswer("n", 3)); got != 1 {
		t.Fatalf("3 -> %d", got)
	}
	if got := BucketOf(q, numAnswer("n", 20)); got != 6 {
		t.Fatalf("20 -> %d", got)
	}
	if got := BucketOf(q, numAnswer("n", 21)); got != -1 {
		t.Fatalf("21 -> %d", got)
	}
	if got := BucketOf(q, numAnswer("n", -1)); got != -1 {
		t.Fatalf("-1 -> %d", got)
	}
}

func TestBucketsFloat(t *testing.T) {
	q := manifest.FeedbackQuestion{Key: "f", Type: manifest.TypeFloat, Min: i64(0), Max: i64(10)}
	bs := Buckets(q)
	if len(bs) != 10 {
		t.Fatalf("len = %d", len(bs))
	}
	if !bs[9].Last {
		t.Fatal("last bucket not marked")
	}
	cases := []struct {
		v    float64
		want int
	}{
		{0, 0}, {0.999, 0}, {1, 1}, {9.999, 9}, {10, 9}, {-0.01, -1}, {10.01, -1},
	}
	for _, tc := range cases {
		if got := BucketOf(q, numAnswer("f", tc.v)); got != tc.want {
			t.Fatalf("%v -> %d, want %d", tc.v, got, tc.want)
		}
	}
}

func TestBucketsEnumAndString(t *testing.T) {
	q := manifest.FeedbackQuestion{Key: "e", Type: manifest.TypeEnum, Values: []string{"b", "a", "c"}}
	bs := Buckets(q)
	if len(bs) != 3 || bs[0].Label != "b" || bs[1].Label != "a" || bs[2].Label != "c" {
		t.Fatalf("buckets = %+v", bs)
	}
	if got := BucketOf(q, textAnswer("e", "a")); got != 1 {
		t.Fatalf("a -> %d", got)
	}
	if got := BucketOf(q, textAnswer("e", "z")); got != -1 {
		t.Fatalf("z -> %d", got)
	}
	if got := BucketOf(q, numAnswer("e", 1)); got != -1 {
		t.Fatalf("number -> %d", got)
	}
	sq := manifest.FeedbackQuestion{Key: "s", Type: manifest.TypeString, MaxLen: intp(10)}
	if len(Buckets(sq)) != 0 {
		t.Fatal("string question has buckets")
	}
	if got := BucketOf(sq, textAnswer("s", "x")); got != -1 {
		t.Fatalf("string -> %d", got)
	}
}
