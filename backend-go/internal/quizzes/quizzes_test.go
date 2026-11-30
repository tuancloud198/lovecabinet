package quizzes

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"lovecabinet/api/internal/core"
)

func decode(t *testing.T, s string) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode %q: %v", s, err)
	}
	return v
}

// normalize makes two JSON-able values comparable (maps of []string vs []any, numbers...).
func normalize(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func fieldOf(body map[string]any, name string) field {
	v, ok := body[name]
	return field{value: v, present: ok}
}

// testdata/drf_cases.json was made by running the Django QuestionSerializer and Python's int() on each body
// (DRF 3.16.1): the Go validation must give the same validated data or the same error body.
func TestSerializerMatchesDRF(t *testing.T) {
	raw, err := os.ReadFile("testdata/drf_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases struct {
		Serializer []struct {
			Body   string         `json:"body"`
			OK     map[string]any `json:"ok"`
			Errors map[string]any `json:"errors"`
		} `json:"serializer"`
		Int []struct {
			Body    string `json:"body"`
			Int     string `json:"int"`
			Invalid bool   `json:"invalid"`
		} `json:"int"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases.Serializer {
		body := decode(t, tc.Body).(map[string]any)
		q, err := validateQuestion(fieldOf(body, "text"), fieldOf(body, "choices"), fieldOf(body, "correct"))
		if tc.OK != nil {
			if err != nil {
				t.Errorf("%s: want valid, got %v", tc.Body, err)
				continue
			}
			got := normalize(t, map[string]any{"text": q.Text, "choices": q.Choices, "correct": q.Correct})
			if want := normalize(t, tc.OK); !reflect.DeepEqual(got, want) {
				t.Errorf("%s: got %v, want %v", tc.Body, got, want)
			}
			continue
		}
		var apiErr *core.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != 400 {
			t.Errorf("%s: want 400, got %v", tc.Body, err)
			continue
		}
		if got, want := normalize(t, apiErr.Body), normalize(t, tc.Errors); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v", tc.Body, got, want)
		}
	}
	for _, tc := range cases.Int {
		n, ok, err := pyIntOf(decode(t, tc.Body))
		if err != nil {
			t.Errorf("%s: %v", tc.Body, err)
			continue
		}
		if tc.Invalid {
			if ok {
				t.Errorf("int(%s): want an error, got %v", tc.Body, n)
			}
			continue
		}
		if !ok || n.String() != tc.Int {
			t.Errorf("int(%s) = %v (%v), want %s", tc.Body, n, ok, tc.Int)
		}
	}
}

// The quiz test's create cases (common/tests.py test_quiz_ask_answer_points_and_streak).
func TestCreateValidation(t *testing.T) {
	try := func(body string) error {
		b := decode(t, body).(map[string]any)
		_, err := validateQuestion(fieldOf(b, "text"), fieldOf(b, "choices"), fieldOf(b, "correct"))
		return err
	}
	if err := try(`{"text": "Màu mình thích?", "choices": ["Đỏ", "đỏ"], "correct": 0}`); err == nil {
		t.Error("duplicate choices accepted")
	}
	if err := try(`{"text": "Màu?", "choices": ["Đỏ", "Xanh"], "correct": 2}`); err == nil {
		t.Error("correct out of range accepted")
	}
	if err := try(`{"text": "Màu mình thích?", "choices": ["Đỏ", "Xanh", "Tím"], "correct": 2}`); err != nil {
		t.Errorf("valid question refused: %v", err)
	}
}

func day(y int, m time.Month, d int) core.Date { return core.NewDate(y, m, d) }

// common/tests.py test_stored_streak_rules, with couples.models.current_streak (core.Couple.CurrentStreak).
func TestStoredStreakRules(t *testing.T) {
	s := streak{}
	for _, d := range []core.Date{day(2026, 11, 1), day(2026, 11, 2), day(2026, 11, 2), day(2026, 11, 3)} { // same day twice counts once
		s, _ = s.extended(d)
	}
	couple := func() *core.Couple {
		return &core.Couple{QuizStreakDay: &s.Day.Time, QuizStreakRun: s.Run, QuizStreakBest: s.Best}
	}
	if cur, best := couple().CurrentStreak(day(2026, 11, 4)); cur != 3 || best != 3 { // alive through the next day
		t.Errorf("got (%d, %d), want (3, 3)", cur, best)
	}
	if cur, best := couple().CurrentStreak(day(2026, 11, 5)); cur != 0 || best != 3 {
		t.Errorf("got (%d, %d), want (0, 3)", cur, best)
	}
	s, _ = s.extended(day(2026, 11, 6)) // after a gap: starts over, the record stays
	if cur, best := couple().CurrentStreak(day(2026, 11, 6)); cur != 1 || best != 3 {
		t.Errorf("got (%d, %d), want (1, 3)", cur, best)
	}
}

func TestExtendedStreak(t *testing.T) {
	d := day(2026, 11, 10)
	if s, changed := (streak{}).extended(d); !changed || s.Run != 1 || s.Best != 1 || !s.Day.Equal(d.Time) {
		t.Errorf("first answer: %+v %v", s, changed)
	}
	prev := day(2026, 11, 9)
	if s, _ := (streak{Day: &prev, Run: 4, Best: 4}).extended(d); s.Run != 5 || s.Best != 5 {
		t.Errorf("consecutive: %+v", s)
	}
	if s, changed := (streak{Day: &d, Run: 4, Best: 7}).extended(d); changed || s.Run != 4 {
		t.Errorf("same day: %+v %v", s, changed)
	}
	later := day(2026, 11, 12)
	if s, _ := (streak{Day: &later, Run: 2, Best: 7}).extended(d); s.Run != 1 || s.Best != 7 || !s.Day.Equal(d.Time) {
		t.Errorf("earlier day starts over: %+v", s)
	}
}

func TestQuestionJSONVisibility(t *testing.T) {
	cfg := core.Config{Location: time.FixedZone("ICT", 7*3600)}
	created := time.Date(2026, 11, 30, 15, 15, 3, 120000000, time.UTC)
	q := &question{ID: 7, CreatedAt: created, Text: "Màu?", Choices: []any{"Đỏ", "Xanh", json.Number("3")}, Correct: 1,
		AuthorID: 1, AuthorName: "Alice", CoupleID: 3}
	if got := questionJSON(cfg, q, 1)["correct"]; got != int64(1) {
		t.Errorf("author sees correct = %v", got)
	}
	partner := questionJSON(cfg, q, 2)
	if partner["correct"] != nil || partner["answer"] != nil {
		t.Errorf("partner before answering: %v", partner)
	}
	if partner["created_at"] != "2026-11-30T22:15:03.120000+07:00" || !reflect.DeepEqual(partner["choices"], []any{"Đỏ", "Xanh", "3"}) {
		t.Errorf("fields: %v", partner)
	}
	q.Answer = &answer{UserID: 2, Choice: 0, AnsweredOn: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), CreatedAt: created.Add(-120 * time.Millisecond)}
	partner = questionJSON(cfg, q, 2)
	want := map[string]any{"user": int64(2), "choice": int64(0), "correct": false, "answered_on": "2026-11-30", "created_at": "2026-11-30T15:15:03+00:00"}
	if partner["correct"] != int64(1) || !reflect.DeepEqual(partner["answer"], want) {
		t.Errorf("partner after answering: %v", partner)
	}
}

func TestPythonRepr(t *testing.T) {
	for in, want := range map[string]string{"1.0": "1.0", "1e16": "1e+16", "1e15": "1000000000000000.0", "0.0001": "0.0001",
		"1e-5": "1e-05", "-0.0": "-0.0", "2.50": "2.5", "1e400": "inf", "-0": "0", "007": "7"} {
		if got := pyNumberStr(json.Number(in)); got != want {
			t.Errorf("str(%s) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"3.0": "3", "3.": "3", "3.00 \n": "3", "3.5": "3.5", "1.0.0": "1.0", "3": "3"} {
		if got := dropDecimal(in); got != want {
			t.Errorf("dropDecimal(%q) = %q, want %q", in, got, want)
		}
	}
}
