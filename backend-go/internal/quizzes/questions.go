package quizzes

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"lovecabinet/api/internal/core"
)

// question is a quizzes_question row with its author's name and its answer (select_related author, answer).
type question struct {
	ID         int64
	CreatedAt  time.Time
	Text       string
	Choices    []any
	Correct    int64
	AuthorID   int64
	AuthorName string
	CoupleID   int64
	Answer     *answer
}

// answer is the partner's quizzes_answer row (one per question).
type answer struct {
	UserID     int64
	Choice     int64
	AnsweredOn time.Time
	CreatedAt  time.Time
}

// Default ordering: Timestamped's -created_at (id as tiebreak).
const selectQuestions = `SELECT q.id, q.created_at, q.text, q.choices, q.correct, q.author_id, u.display_name, q.couple_id,
	a.user_id, a.choice, a.answered_on, a.created_at
	FROM quizzes_question q JOIN users_user u ON u.id = q.author_id LEFT JOIN quizzes_answer a ON a.question_id = q.id`

func loadQuestions(ctx context.Context, db core.Querier, where string, args ...any) ([]*question, error) {
	rows, err := db.Query(ctx, selectQuestions+` WHERE `+where+` ORDER BY q.created_at DESC, q.id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []*question{}
	for rows.Next() {
		q := &question{}
		var choices []byte
		var userID, choice *int64
		var answeredOn, answeredAt *time.Time
		if err := rows.Scan(&q.ID, &q.CreatedAt, &q.Text, &choices, &q.Correct, &q.AuthorID, &q.AuthorName, &q.CoupleID,
			&userID, &choice, &answeredOn, &answeredAt); err != nil {
			return nil, err
		}
		dec := json.NewDecoder(strings.NewReader(string(choices)))
		dec.UseNumber()
		var decoded any
		if err := dec.Decode(&decoded); err != nil {
			return nil, err
		}
		q.Choices, _ = decoded.([]any)
		if userID != nil {
			q.Answer = &answer{UserID: *userID, Choice: *choice, AnsweredOn: *answeredOn, CreatedAt: *answeredAt}
		}
		list = append(list, q)
	}
	return list, rows.Err()
}

// getQuestion is the viewset's get_object(): the question in the couple, or DRF's 404.
func getQuestion(ctx context.Context, db core.Querier, coupleID, id int64) (*question, error) {
	list, err := loadQuestions(ctx, db, `q.couple_id = $1 AND q.id = $2`, coupleID, id)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, core.NoMatch("Question")
	}
	return list[0], nil
}

// questionJSON is QuestionSerializer for `viewer`: id, author, author_name, text, choices, correct (null for the
// partner until answered), answer (null or {user, choice, correct, answered_on, created_at}), created_at.
func questionJSON(cfg core.Config, q *question, viewer int64) map[string]any {
	choices := make([]any, len(q.Choices))
	for i, c := range q.Choices {
		choices[i] = choiceJSON(c)
	}
	var correct any = q.Correct
	if q.AuthorID != viewer && q.Answer == nil { // the partner only learns the right answer after answering
		correct = nil
	}
	var ans any
	if a := q.Answer; a != nil {
		// A SerializerMethodField's raw date and datetime, rendered by orjson: the datetime as Django loads it
		// (UTC, "+00:00"), not in local time like the DateTimeFields.
		ans = map[string]any{"user": a.UserID, "choice": a.Choice, "correct": a.Choice == q.Correct,
			"answered_on": core.DateOf(a.AnsweredOn).String(), "created_at": orjsonUTC(a.CreatedAt)}
	}
	return map[string]any{
		"id": q.ID, "author": q.AuthorID, "author_name": q.AuthorName, "text": q.Text, "choices": choices,
		"correct": correct, "answer": ans, "created_at": cfg.DateTime(q.CreatedAt),
	}
}

// choiceJSON is ListField(child=CharField).to_representation of one stored choice: str(item), None kept.
func choiceJSON(c any) any {
	switch t := c.(type) {
	case nil:
		return nil
	case string:
		return t
	case json.Number:
		return pyNumberStr(t)
	case bool:
		if t {
			return "True"
		}
		return "False"
	}
	return fmt.Sprint(c)
}

// orjsonUTC is how orjson writes an aware UTC datetime: "2026-11-30T15:15:03.120000+00:00" (no fraction
// when the microseconds are 0).
func orjsonUTC(t time.Time) string {
	t = t.UTC()
	s := t.Format("2006-01-02T15:04:05")
	if us := t.Nanosecond() / 1000; us != 0 {
		s += fmt.Sprintf(".%06d", us)
	}
	return s + "+00:00"
}

// ListJSON is GET /api/quiz-questions/: every question of the user's couple, newest first (also the `quiz`
// of GET /api/bootstrap/ for apps from before).
func ListJSON(c *core.Ctx) ([]map[string]any, error) {
	couple, err := c.CoupleFor()
	if err != nil {
		return nil, err
	}
	list, err := loadQuestions(c.Context(), c.DB, `q.couple_id = $1`, couple.ID)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(list))
	for i, q := range list {
		out[i] = questionJSON(c.Cfg, q, c.User.ID)
	}
	return out, nil
}
