package quizzes

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// What DRF's fields and Python's builtins do with request values, exactly, for the question serializer and the
// answer view: CharField (str() of numbers, strip, blank/null/invalid, validators collected), IntegerField
// (int(str(value)) after dropping a trailing ".0"), ListField (per-item errors keyed by index) and int().

// pyIsSpace is Python's str.isspace (also what str.strip() and re's \s use): Go's unicode.IsSpace plus the
// ASCII separators \x1c-\x1f.
func pyIsSpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

func pyStrip(s string) string { return strings.TrimFunc(s, pyIsSpace) }

// isFloatLiteral: Python's json makes a float of a number with a fraction or an exponent, else an int.
func isFloatLiteral(n json.Number) bool { return strings.ContainsAny(string(n), ".eE") }

// pyFloatRepr is Python's repr(float): the shortest digits, fixed notation for exponents -4..15 (with ".0"
// when integral), else scientific ("1e+16", "1.5e-07").
func pyFloatRepr(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	case math.IsNaN(f):
		return "nan"
	}
	sci := strconv.FormatFloat(f, 'e', -1, 64)
	exp, _ := strconv.Atoi(sci[strings.IndexByte(sci, 'e')+1:])
	if exp < -4 || exp >= 16 {
		return sci
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// pyNumberStr is str() of the number Python's json parser makes of a JSON number literal.
func pyNumberStr(n json.Number) string {
	if isFloatLiteral(n) {
		f, _ := strconv.ParseFloat(string(n), 64) // out of range: ±Inf, like Python's float()
		return pyFloatRepr(f)
	}
	i, ok := new(big.Int).SetString(string(n), 10)
	if !ok {
		return string(n)
	}
	return i.String()
}

// pyTypeName is type(value).__name__ for a decoded JSON value.
func pyTypeName(v any) string {
	switch t := v.(type) {
	case []any:
		return "list"
	case map[string]any:
		return "dict"
	case string:
		return "str"
	case bool:
		return "bool"
	case nil:
		return "NoneType"
	case json.Number:
		if isFloatLiteral(t) {
			return "float"
		}
		return "int"
	}
	return "dict"
}

// digitValue is the value of a Unicode decimal digit (category Nd): digits come in contiguous runs of 0-9.
func digitValue(r rune) int64 {
	if r >= '0' && r <= '9' {
		return int64(r - '0')
	}
	start := r
	for unicode.IsDigit(start - 1) {
		start--
	}
	return int64(r-start) % 10
}

// pyInt is Python's int(s) for a string: surrounding whitespace, an optional sign, decimal digits (any
// script) with single underscores between them.
func pyInt(s string) (*big.Int, bool) {
	s = pyStrip(s)
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg = s[0] == '-'
		s = s[1:]
	}
	if s == "" {
		return nil, false
	}
	n := new(big.Int)
	ten := big.NewInt(10)
	prevDigit := false
	for i, r := range s {
		switch {
		case unicode.IsDigit(r):
			n.Mul(n, ten).Add(n, big.NewInt(digitValue(r)))
			prevDigit = true
		case r == '_' && prevDigit && i+1 < len(s):
			prevDigit = false
		default:
			return nil, false
		}
	}
	if !prevDigit {
		return nil, false
	}
	if neg {
		n.Neg(n)
	}
	return n, true
}

// pyIntOf is Python's int(value) for a decoded request value (the answer view's int(request.data.get(...))):
// ints as they are, floats truncated, True/False 1/0, strings parsed; None, lists and dicts fail (TypeError).
// A float too large for Python (a literal like 1e400) is an OverflowError there, a server error: err != nil.
func pyIntOf(v any) (*big.Int, bool, error) {
	switch t := v.(type) {
	case bool:
		if t {
			return big.NewInt(1), true, nil
		}
		return big.NewInt(0), true, nil
	case string:
		n, ok := pyInt(t)
		return n, ok, nil
	case json.Number:
		if !isFloatLiteral(t) {
			n, ok := new(big.Int).SetString(string(t), 10)
			return n, ok, nil
		}
		f, _ := strconv.ParseFloat(string(t), 64)
		if math.IsInf(f, 0) {
			return nil, false, fmt.Errorf("OverflowError: cannot convert float infinity to integer")
		}
		n, _ := new(big.Float).SetFloat64(math.Trunc(f)).Int(nil)
		return n, true, nil
	}
	return nil, false, nil
}

// field is one serializer field's input: absent (missing) or a value (possibly nil = JSON null).
type field struct {
	value   any
	present bool
}

const (
	msgRequired = "This field is required."
	msgNull     = "This field may not be null."
	msgBlank    = "This field may not be blank."
)

// charField is DRF's CharField(max_length=maxLen) (trim_whitespace, not blank, not null) on one value:
// the cleaned string, or its error messages.
func charField(v any, maxLen int) (string, []string) {
	if s, ok := v.(string); ok && pyStrip(s) == "" {
		return "", []string{msgBlank}
	}
	var s string
	switch t := v.(type) {
	case nil:
		return "", []string{msgNull}
	case string:
		s = pyStrip(t)
	case json.Number:
		s = pyStrip(pyNumberStr(t))
	default: // bool, list, dict
		return "", []string{"Not a valid string."}
	}
	var errs []string
	if utf8.RuneCountInString(s) > maxLen {
		errs = append(errs, fmt.Sprintf("Ensure this field has no more than %d characters.", maxLen))
	}
	if strings.ContainsRune(s, 0) {
		errs = append(errs, "Null characters are not allowed.")
	}
	return s, errs
}

// dropDecimal is IntegerField's re_decimal (r'\.0*\s*$') removed: "3.0" -> "3", "3." -> "3".
func dropDecimal(s string) string {
	i := strings.LastIndexByte(s, '.')
	if i < 0 {
		return s
	}
	rest := strings.TrimLeft(s[i+1:], "0")
	if strings.TrimFunc(rest, pyIsSpace) != "" {
		return s
	}
	return s[:i]
}

// integerField is DRF's IntegerField(min_value=min) on one (non-null) value.
func integerField(v any, min int64) (*big.Int, []string) {
	var s string
	switch t := v.(type) {
	case string:
		if utf8.RuneCountInString(t) > 1000 {
			return nil, []string{"String value too large."}
		}
		s = t
	case json.Number:
		s = pyNumberStr(t)
	default: // str(True), str([..]) never parse
		return nil, []string{"A valid integer is required."}
	}
	n, ok := pyInt(dropDecimal(s))
	if !ok {
		return nil, []string{"A valid integer is required."}
	}
	if n.Cmp(big.NewInt(min)) < 0 {
		return nil, []string{fmt.Sprintf("Ensure this value is greater than or equal to %d.", min)}
	}
	return n, nil
}
