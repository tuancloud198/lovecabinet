package quizzes

import (
	"math/big"
	"mime"
	"regexp"
	"sort"
	"strconv"

	"golang.org/x/text/cases"

	"lovecabinet/api/internal/core"
)

// newQuestion is a valid QuestionSerializer input.
type newQuestion struct {
	Text    string
	Choices []string
	Correct int64
}

const (
	msgDuplicate = "Các lựa chọn không được trùng nhau."
	msgPickRight = "Hãy chọn đáp án đúng."
)

// validateQuestion is QuestionSerializer.is_valid() for a create: text (max 200), choices (2-4 strings of at
// most 100 characters, case-insensitively distinct), correct (an int >= 0); every field's errors together,
// then validate(): correct must index a choice. Errors are DRF's 400 bodies.
func validateQuestion(text, choices, correct field) (*newQuestion, error) {
	errs := map[string]any{}
	q := &newQuestion{}

	switch {
	case !text.present:
		errs["text"] = []string{msgRequired}
	default:
		s, msgs := charField(text.value, 200)
		if msgs != nil {
			errs["text"] = msgs
		}
		q.Text = s
	}

	switch list, ok := choices.value.([]any); {
	case !choices.present:
		errs["choices"] = []string{msgRequired}
	case choices.value == nil:
		errs["choices"] = []string{msgNull}
	case !ok:
		errs["choices"] = []string{`Expected a list of items but got type "` + pyTypeName(choices.value) + `".`}
	default:
		items := map[string][]string{}
		for i, item := range list {
			s, msgs := charField(item, 100)
			if msgs != nil {
				items[strconv.Itoa(i)] = msgs
			}
			q.Choices = append(q.Choices, s)
		}
		switch {
		case len(items) > 0:
			errs["choices"] = items
		case len(list) > 4:
			errs["choices"] = []string{"Ensure this field has no more than 4 elements."}
		case len(list) < 2:
			errs["choices"] = []string{"Ensure this field has at least 2 elements."}
		case !distinct(q.Choices):
			errs["choices"] = []string{msgDuplicate}
		}
	}

	var right *big.Int
	switch {
	case !correct.present:
		errs["correct"] = []string{msgRequired}
	case correct.value == nil:
		errs["correct"] = []string{msgNull}
	default:
		n, msgs := integerField(correct.value, 0)
		if msgs != nil {
			errs["correct"] = msgs
		}
		right = n
	}

	if len(errs) > 0 {
		return nil, &core.APIError{Status: 400, Body: errs}
	}
	if right.Cmp(big.NewInt(int64(len(q.Choices)))) >= 0 {
		return nil, core.NonField(msgPickRight)
	}
	q.Correct = right.Int64()
	return q, nil
}

// distinct is validate_choices: no two choices equal after Unicode case folding (Python's casefold()).
func distinct(choices []string) bool {
	seen := map[string]bool{}
	for _, c := range choices {
		seen[cases.Fold().String(c)] = true
	}
	return len(seen) == len(choices)
}

// requestInput reads serializer fields from the request body the way DRF does: a JSON object's keys, or a
// form's last value for a key (QueryDict), with lists from repeated keys or "name[0]", "name[1]"... keys.
type requestInput struct {
	data map[string]any
	form map[string][]string // nil unless the body is a form
}

func newRequestInput(c *core.Ctx) (*requestInput, error) {
	data, err := c.Data()
	if err != nil {
		return nil, err
	}
	in := &requestInput{data: data}
	ctype, _, _ := mime.ParseMediaType(c.R.Header.Get("Content-Type"))
	switch ctype {
	case "multipart/form-data":
		in.form = map[string][]string{}
		if c.R.MultipartForm != nil {
			in.form = c.R.MultipartForm.Value
		}
	case "application/x-www-form-urlencoded":
		in.form = c.R.PostForm
	}
	return in, nil
}

// get is Field.get_value + QueryDict.get / __getitem__ (the last value).
func (in *requestInput) get(name string) field {
	if in.form != nil {
		values := in.form[name]
		if len(values) == 0 {
			return field{}
		}
		return field{value: values[len(values)-1], present: true}
	}
	v, ok := in.data[name]
	return field{value: v, present: ok}
}

// list is ListField.get_value: getlist(name), else parse_html_list(name[0], name[1], ...).
func (in *requestInput) list(name string) field {
	if in.form == nil {
		return in.get(name)
	}
	if values := in.form[name]; len(values) > 0 {
		items := make([]any, len(values))
		for i, v := range values {
			items[i] = v
		}
		return field{value: items, present: true}
	}
	pattern := regexp.MustCompile(`^` + regexp.QuoteMeta(name) + `\[([0-9]+)\](.*)$`)
	keys := make([]string, 0, len(in.form))
	for k := range in.form {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	found := map[int]any{}
	for _, k := range keys {
		m := pattern.FindStringSubmatch(k)
		if m == nil || len(in.form[k]) == 0 {
			continue
		}
		idx, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		if m[2] == "" {
			found[idx] = in.form[k][len(in.form[k])-1]
		} else {
			found[idx] = map[string]any{m[2]: in.form[k]} // a nested dict: not a valid string
		}
	}
	if len(found) == 0 {
		return field{}
	}
	idxs := make([]int, 0, len(found))
	for i := range found {
		idxs = append(idxs, i)
	}
	sort.Ints(idxs)
	items := make([]any, len(idxs))
	for i, idx := range idxs {
		items[i] = found[idx]
	}
	return field{value: items, present: true}
}
