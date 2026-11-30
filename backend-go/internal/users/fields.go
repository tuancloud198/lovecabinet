package users

import (
	"encoding/json"
	"fmt"
	"mime"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"lovecabinet/api/internal/core"
)

// Field validation exactly as DRF's CharField / DateField do it for these serializers (core.Form covers the
// common cases; these add what the user serializers rely on: model validators run before max_length, null
// characters are refused, booleans aren't strings, form posts send "" for an empty date).

// Validator returns an error message, or "".
type Validator func(string) string

// CharField is DRF's CharField(required, allow_blank, max_length) with extra (model) validators that run
// before the max length check; every failing validator's message is reported, like DRF's run_validators.
// Returns (trimmed value, given and valid).
func CharField(f *core.Form, name string, required, allowBlank bool, maxLen int, validators ...Validator) (string, bool) {
	raw, present := f.Data[name]
	if !present {
		if required && !f.Partial {
			f.Errs.Add(name, "This field is required.")
		}
		return "", false
	}
	if raw == nil {
		f.Errs.Add(name, "This field may not be null.")
		return "", false
	}
	var s string
	switch v := raw.(type) {
	case string:
		s = v
	case json.Number:
		s = v.String()
	default: // bool, list, dict
		f.Errs.Add(name, "Not a valid string.")
		return "", false
	}
	s = pyStrip(s)
	if s == "" {
		if !allowBlank {
			f.Errs.Add(name, "This field may not be blank.")
			return "", false
		}
		return "", true
	}
	var msgs []string
	for _, v := range validators {
		if msg := v(s); msg != "" {
			msgs = append(msgs, msg)
		}
	}
	if maxLen > 0 && utf8.RuneCountInString(s) > maxLen {
		msgs = append(msgs, fmt.Sprintf("Ensure this field has no more than %d characters.", maxLen))
	}
	if strings.ContainsRune(s, 0) {
		msgs = append(msgs, "Null characters are not allowed.")
	}
	if len(msgs) > 0 {
		for _, m := range msgs {
			f.Errs.Add(name, m)
		}
		return "", false
	}
	return s, true
}

// UsernameValid is Django's UnicodeUsernameValidator: ^[\w.@+-]+\Z, \w being Python's Unicode word
// characters (letters, digits/numerics, underscore; not combining marks).
func UsernameValid(s string) string {
	for _, r := range s {
		if r == '.' || r == '@' || r == '+' || r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) {
			continue
		}
		return "Enter a valid username. This value may contain only letters, numbers, and @/./+/-/_ characters."
	}
	return ""
}

var dateRE = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})\n?$`)

// parseDate is django.utils.dateparse.parse_date as DRF's DateField uses it: date.fromisoformat
// (YYYY-MM-DD / YYYYMMDD), else the YYYY-M-D pattern.
func parseDate(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02", "20060102"} {
		if len(s) == len(layout) {
			if t, err := time.Parse(layout, s); err == nil && t.Year() >= 1 {
				return t, true
			}
		}
	}
	m := dateRE.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}, false
	}
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d, _ := strconv.Atoi(m[3])
	if y < 1 {
		return time.Time{}, false
	}
	date, ok := core.Exact(y, time.Month(mo), d)
	if !ok || mo < 1 || mo > 12 {
		return time.Time{}, false
	}
	return date.Time, true
}

// DateField is DRF's DateField(allow_null=True, required=False). In a form post an empty value means null
// (DRF's get_value for HTML input); in JSON "" is a wrong format. Returns (date or nil, given and valid).
func DateField(f *core.Form, name string, isForm bool) (*time.Time, bool) {
	raw, present := f.Data[name]
	if !present {
		return nil, false
	}
	if raw == nil {
		return nil, true
	}
	s, ok := raw.(string)
	if ok && s == "" && isForm {
		return nil, true
	}
	if ok {
		if t, valid := parseDate(s); valid {
			return &t, true
		}
	}
	f.Errs.Add(name, "Date has wrong format. Use one of these formats instead: YYYY-MM-DD.")
	return nil, false
}

// IsForm reports a form post (urlencoded / multipart) rather than JSON.
func IsForm(c *core.Ctx) bool {
	ctype, _, _ := mime.ParseMediaType(c.R.Header.Get("Content-Type"))
	return ctype == "multipart/form-data" || ctype == "application/x-www-form-urlencoded"
}
