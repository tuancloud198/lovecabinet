package core

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Form validates a request body field by field like a DRF serializer: each getter returns the parsed value
// and whether the field was given; problems are collected in Errs with DRF's default messages. Partial
// (PATCH) skips "required". Call Err() at the end.
type Form struct {
	Data    map[string]any
	Partial bool
	Errs    Errors
}

func NewForm(data map[string]any, partial bool) *Form {
	return &Form{Data: data, Partial: partial, Errs: Errors{}}
}

func (f *Form) Err() error { return f.Errs.Err() }

// Has reports whether the field is present in the body.
func (f *Form) Has(name string) bool { _, ok := f.Data[name]; return ok }

func (f *Form) missing(name string, required bool) bool {
	if _, ok := f.Data[name]; ok {
		return false
	}
	if required && !f.Partial {
		f.Errs.Add(name, "This field is required.")
	}
	return true
}

// Str is a CharField. allowBlank: blank=True; maxLen 0 = no limit. Leading/trailing spaces are trimmed
// (DRF's trim_whitespace). Returns (value, given).
func (f *Form) Str(name string, required, allowBlank bool, maxLen int) (string, bool) {
	if f.missing(name, required) {
		return "", false
	}
	raw := f.Data[name]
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
	default: // bools too
		f.Errs.Add(name, "Not a valid string.")
		return "", false
	}
	s = strings.TrimSpace(s)
	if s == "" && !allowBlank {
		f.Errs.Add(name, "This field may not be blank.")
		return "", false
	}
	if maxLen > 0 && utf8.RuneCountInString(s) > maxLen {
		f.Errs.Add(name, fmt.Sprintf("Ensure this field has no more than %d characters.", maxLen))
		return "", false
	}
	return s, true
}

// number reads a JSON number or numeric string as text.
func (f *Form) number(name string, raw any) (string, bool) {
	switch v := raw.(type) {
	case json.Number:
		return v.String(), true
	case string:
		return strings.TrimSpace(v), true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	}
	return "", false
}

var trailingZeros = regexp.MustCompile(`\.0*\s*$`)

// pyInt is IntegerField's int(re_decimal.sub(”, str(data))): "3", " 3", "3.00" are 3; "1e3" or 3.5 are not.
// A JSON number is a Python float when not an integer literal: integral values below 1e16 pass (str() of
// a larger float uses an exponent, which int() refuses).
func pyInt(raw any) (int64, bool) {
	switch v := raw.(type) {
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(trailingZeros.ReplaceAllString(v, "")), 10, 64)
		return n, err == nil
	case json.Number:
		if n, err := strconv.ParseInt(v.String(), 10, 64); err == nil {
			return n, true
		}
		fl, err := strconv.ParseFloat(v.String(), 64)
		if err != nil || fl != math.Trunc(fl) || math.Abs(fl) >= 1e16 {
			return 0, false
		}
		return int64(fl), true
	}
	return 0, false
}

// Int is an IntegerField with optional bounds (nil = none). nullable: allow_null.
func (f *Form) Int(name string, required bool, min, max *int64) (*int64, bool) {
	if f.missing(name, required) {
		return nil, false
	}
	raw := f.Data[name]
	if raw == nil {
		f.Errs.Add(name, "This field may not be null.")
		return nil, false
	}
	if str, isStr := raw.(string); isStr && len(str) > 1000 {
		f.Errs.Add(name, "String value too large.")
		return nil, false
	}
	n, ok := pyInt(raw)
	if !ok {
		f.Errs.Add(name, "A valid integer is required.")
		return nil, false
	}
	if min != nil && n < *min {
		f.Errs.Add(name, fmt.Sprintf("Ensure this value is greater than or equal to %d.", *min))
		return nil, false
	}
	if max != nil && n > *max {
		f.Errs.Add(name, fmt.Sprintf("Ensure this value is less than or equal to %d.", *max))
		return nil, false
	}
	return &n, true
}

// Float is a FloatField with bounds; allowNull: null accepted (returns nil, true).
func (f *Form) Float(name string, required, allowNull bool, min, max *float64) (*float64, bool) {
	if f.missing(name, required) {
		return nil, false
	}
	raw := f.Data[name]
	if raw == nil {
		if allowNull {
			return nil, true
		}
		f.Errs.Add(name, "This field may not be null.")
		return nil, false
	}
	if b, isBool := raw.(bool); isBool { // float(True) == 1.0
		raw = json.Number("0")
		if b {
			raw = json.Number("1")
		}
	}
	s, ok := f.number(name, raw)
	v, err := strconv.ParseFloat(s, 64)
	if !ok || err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		f.Errs.Add(name, "A valid number is required.")
		return nil, false
	}
	if min != nil && v < *min {
		f.Errs.Add(name, fmt.Sprintf("Ensure this value is greater than or equal to %s.", fmtNum(*min)))
		return nil, false
	}
	if max != nil && v > *max {
		f.Errs.Add(name, fmt.Sprintf("Ensure this value is less than or equal to %s.", fmtNum(*max)))
		return nil, false
	}
	return &v, true
}

func fmtNum(v float64) string {
	if v == math.Trunc(v) {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// Date is a DateField ("YYYY-MM-DD"); allowNull: null/"" accepted as nil.
func (f *Form) Date(name string, required, allowNull bool) (*time.Time, bool) {
	if f.missing(name, required) {
		return nil, false
	}
	raw := f.Data[name]
	if raw == nil {
		if allowNull {
			return nil, true
		}
		f.Errs.Add(name, "This field may not be null.")
		return nil, false
	}
	s, ok := raw.(string)
	if !ok {
		f.Errs.Add(name, "Date has wrong format. Use one of these formats instead: YYYY-MM-DD.")
		return nil, false
	}
	d, valid := ParseDate(s)
	if !valid {
		f.Errs.Add(name, "Date has wrong format. Use one of these formats instead: YYYY-MM-DD.")
		return nil, false
	}
	return &d.Time, true
}

// Choice is a ChoiceField over allowed values.
func (f *Form) Choice(name string, required bool, allowed []string) (string, bool) {
	if f.missing(name, required) {
		return "", false
	}
	raw := f.Data[name]
	s, _ := f.number(name, raw)
	if str, ok := raw.(string); ok {
		s = str
	}
	if b, ok := raw.(bool); ok { // str(True)
		s = map[bool]string{true: "True", false: "False"}[b]
	}
	for _, a := range allowed {
		if s == a {
			return s, true
		}
	}
	if raw == nil {
		f.Errs.Add(name, "This field may not be null.")
	} else {
		f.Errs.Add(name, fmt.Sprintf("\"%s\" is not a valid choice.", s))
	}
	return "", false
}

// Bool is a BooleanField.
func (f *Form) Bool(name string, required bool) (bool, bool) {
	if f.missing(name, required) {
		return false, false
	}
	switch v := f.Data[name].(type) {
	case bool:
		return v, true
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "1", "yes", "on", "y", "t":
			return true, true
		case "false", "0", "no", "off", "n", "f":
			return false, true
		}
	case json.Number:
		if v.String() == "1" {
			return true, true
		}
		if v.String() == "0" {
			return false, true
		}
	}
	f.Errs.Add(name, "Must be a valid boolean.")
	return false, false
}

// List is a ListField's raw items (maxLen 0 = no limit).
func (f *Form) List(name string, required bool, maxLen int) ([]any, bool) {
	if f.missing(name, required) {
		return nil, false
	}
	items, ok := f.Data[name].([]any)
	if !ok {
		if s, isStr := f.Data[name].(string); isStr {
			_ = s
			f.Errs.Add(name, "Expected a list of items but got type \"str\".")
		} else {
			f.Errs.Add(name, "Expected a list of items but got type \""+jsonTypeName(f.Data[name])+"\".")
		}
		return nil, false
	}
	if maxLen > 0 && len(items) > maxLen {
		f.Errs.Add(name, fmt.Sprintf("Ensure this field has no more than %d elements.", maxLen))
		return nil, false
	}
	return items, true
}

// Pk is a PrimaryKeyRelatedField's id ("Incorrect type..." for non-numbers).
func (f *Form) Pk(name string, required bool) (*int64, bool) {
	if f.missing(name, required) {
		return nil, false
	}
	raw := f.Data[name]
	if raw == nil {
		f.Errs.Add(name, "This field may not be null.")
		return nil, false
	}
	var n int64
	var err error
	switch v := raw.(type) {
	case string:
		n, err = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	case json.Number: // a float: the lookup finds nothing unless it's integral
		n, err = strconv.ParseInt(v.String(), 10, 64)
		if fl, ferr := strconv.ParseFloat(v.String(), 64); err != nil && ferr == nil {
			if fl != math.Trunc(fl) {
				f.Errs.Add(name, fmt.Sprintf("Invalid pk \"%s\" - object does not exist.", v.String()))
				return nil, false
			}
			n, err = int64(fl), nil
		}
	default: // bool, list, dict
		err = strconv.ErrSyntax
	}
	if err != nil {
		f.Errs.Add(name, fmt.Sprintf("Incorrect type. Expected pk value, received %s.", jsonTypeName(raw)))
		return nil, false
	}
	return &n, true
}

// MissingPk adds DRF's "object does not exist" for a related id.
func (f *Form) MissingPk(name string, id int64) {
	f.Errs.Add(name, fmt.Sprintf("Invalid pk \"%d\" - object does not exist.", id))
}

// Int64p / Float64p are pointer helpers for bounds.
func Int64p(n int64) *int64       { return &n }
func Float64p(n float64) *float64 { return &n }
