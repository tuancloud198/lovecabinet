// Package quizzes ports backend/quizzes (see backend-go/PORTING.md): the couple quiz. One partner writes a
// multiple-choice question (about themselves), the other answers it once; each answer earns the pet points
// (within the daily limit) and keeps the couple's daily streak.
package quizzes

import (
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"lovecabinet/api/internal/core"
)

const (
	msgOwnQuestion   = "Câu này là của bạn, để người ấy trả lời nhé."
	msgAnswered      = "Câu này đã được trả lời rồi."
	msgBadChoice     = "Lựa chọn không hợp lệ."
	msgAuthorDeletes = "Chỉ người tạo mới xóa được câu hỏi."
	msgKeepAnswered  = "Câu đã được trả lời thì không xóa được."
)

// Register adds QuestionViewSet's routes (http_method_names get/post/delete: anything else, HEAD and OPTIONS
// included, is a 405 once authenticated).
func Register(app *core.App, mux *http.ServeMux) {
	notAllowed := func(c *core.Ctx) error { return core.MethodNotAllowed(c.R.Method) }
	app.Route(mux, "/api/quiz-questions/{$}", core.Authenticated, map[string]core.Handler{
		"GET": list, "POST": create, "HEAD": notAllowed, "OPTIONS": notAllowed,
	})
	app.Route(mux, "/api/quiz-questions/{id}/{$}", core.Authenticated, map[string]core.Handler{
		"GET": retrieve, "DELETE": destroy, "HEAD": notAllowed, "OPTIONS": notAllowed,
	})
	app.Route(mux, "/api/quiz-questions/{id}/answer/{$}", core.Authenticated, map[string]core.Handler{
		"POST": answerQuestion, "HEAD": notAllowed, "OPTIONS": notAllowed,
	})
}

func list(c *core.Ctx) error {
	out, err := ListJSON(c)
	if err != nil {
		return err
	}
	return c.JSON(200, out)
}

// object is get_object(): the couple first (400 when not paired), then the id (Django's int() of the URL
// value: not a number = "Not found."; out of range = no match), then the question in that couple.
func object(c *core.Ctx) (*question, error) {
	couple, err := c.CoupleFor()
	if err != nil {
		return nil, err
	}
	n, ok := pyInt(c.R.PathValue("id"))
	if !ok {
		return nil, core.NotFoundDefault()
	}
	if !n.IsInt64() {
		return nil, core.NoMatch("Question")
	}
	return getQuestion(c.Context(), c.DB, couple.ID, n.Int64())
}

func retrieve(c *core.Ctx) error {
	q, err := object(c)
	if err != nil {
		return err
	}
	return c.JSON(200, questionJSON(c.Cfg, q, c.User.ID))
}

// create: validated first, then the couple (author = you, couple = yours).
func create(c *core.Ctx) error {
	in, err := newRequestInput(c)
	if err != nil {
		return err
	}
	v, err := validateQuestion(in.get("text"), in.list("choices"), in.get("correct"))
	if err != nil {
		return err
	}
	couple, err := c.CoupleFor()
	if err != nil {
		return err
	}
	q := &question{CreatedAt: time.Now().Truncate(time.Microsecond), Text: v.Text, Correct: v.Correct,
		AuthorID: c.User.ID, AuthorName: c.User.DisplayName, CoupleID: couple.ID}
	for _, s := range v.Choices {
		q.Choices = append(q.Choices, s)
	}
	err = c.DB.QueryRow(c.Context(), `INSERT INTO quizzes_question (created_at, text, choices, correct, author_id, couple_id)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`, q.CreatedAt, q.Text, v.Choices, q.Correct, q.AuthorID, q.CoupleID).Scan(&q.ID)
	if err != nil {
		return err
	}
	return c.JSON(201, questionJSON(c.Cfg, q, c.User.ID))
}

// destroy: only the author, only while unanswered (answered questions are kept as history).
func destroy(c *core.Ctx) error {
	q, err := object(c)
	if err != nil {
		return err
	}
	if q.AuthorID != c.User.ID {
		return core.Forbidden(msgAuthorDeletes)
	}
	if q.Answer != nil {
		return core.Invalid(msgKeepAnswered)
	}
	// Django cascades to the answer in Python (no ON DELETE CASCADE in the database).
	err = core.InTx(c.Context(), c.DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(c.Context(), `DELETE FROM quizzes_answer WHERE question_id = $1`, q.ID); err != nil {
			return err
		}
		_, err := tx.Exec(c.Context(), `DELETE FROM quizzes_question WHERE id = $1`, q.ID)
		return err
	})
	if err != nil {
		return err
	}
	return c.NoContent()
}

// answerQuestion is POST /api/quiz-questions/{id}/answer/ {choice}: the partner's answer, once. Returns the
// question (now with its answer and the right choice), the points given (0 once the day's limit is reached)
// and the couple's streak after it.
func answerQuestion(c *core.Ctx) error {
	q, err := object(c)
	if err != nil {
		return err
	}
	in, err := newRequestInput(c)
	if err != nil {
		return err
	}
	// int(request.data.get('choice'))
	raw := in.get("choice")
	n, ok, err := pyIntOf(raw.value)
	if err != nil {
		return err
	}
	if !ok {
		return core.Invalid(msgBadChoice)
	}
	// services.answer_question
	if q.AuthorID == c.User.ID {
		return core.Forbidden(msgOwnQuestion)
	}
	if q.Answer != nil {
		return core.Invalid(msgAnswered)
	}
	if n.Sign() < 0 || !n.IsInt64() || n.Int64() >= int64(len(q.Choices)) {
		return core.Invalid(msgBadChoice)
	}
	choice := n.Int64()
	var points int64
	err = core.InTx(c.Context(), c.DB, func(tx pgx.Tx) error {
		answeredOn := c.Cfg.Today()
		_, err := tx.Exec(c.Context(), `INSERT INTO quizzes_answer (created_at, question_id, user_id, choice, answered_on) VALUES ($1, $2, $3, $4, $5)`,
			time.Now().Truncate(time.Microsecond), q.ID, c.User.ID, choice, answeredOn.Time)
		if err != nil {
			return err
		}
		if points, err = core.Award(c.Context(), tx, c.Cfg, q.CoupleID, core.QuizPoints); err != nil {
			return err
		}
		return extendStreak(c.Context(), tx, q.CoupleID, answeredOn)
	})
	if isIntegrityError(err) { // answered at the same moment from another device
		return core.Invalid(msgAnswered)
	}
	if err != nil {
		return err
	}
	c.ForgetCouple() // points and streak changed
	if q, err = getQuestion(c.Context(), c.DB, q.CoupleID, q.ID); err != nil {
		return err
	}
	var day *time.Time
	stored := core.Couple{}
	err = c.DB.QueryRow(c.Context(), `SELECT quiz_streak_day, quiz_streak_run, quiz_streak_best FROM couples_couple WHERE id = $1`, q.CoupleID).
		Scan(&day, &stored.QuizStreakRun, &stored.QuizStreakBest)
	if err != nil {
		return err
	}
	stored.QuizStreakDay = day
	current, longest := stored.CurrentStreak(c.Cfg.Today())
	return c.JSON(200, map[string]any{"question": questionJSON(c.Cfg, q, c.User.ID), "points": points, "streak": current, "max_streak": longest})
}

// isIntegrityError is Django's IntegrityError: any integrity constraint violation (class 23), e.g. the
// answer's unique question, or the question deleted meanwhile (its foreign key, checked at commit).
func isIntegrityError(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && len(pgErr.Code) == 5 && pgErr.Code[:2] == "23"
}
