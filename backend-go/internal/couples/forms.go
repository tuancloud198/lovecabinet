package couples

import (
	"fmt"
	"mime"
	"time"

	"lovecabinet/api/internal/core"
)

// FormBlanks applies what DRF's Field.get_value does with "" in HTML form input (multipart / urlencoded;
// JSON bodies are left alone): a nullable field sent as "" becomes null, an optional (required=False)
// field sent as "" counts as not sent. Fields that allow blank keep "" (leave them out of both lists).
// Shared by the couples, cabinets, jars and events serializers.
func FormBlanks(c *core.Ctx, data map[string]any, nullable, optional []string) map[string]any {
	ctype, _, _ := mime.ParseMediaType(c.R.Header.Get("Content-Type"))
	if ctype != "multipart/form-data" && ctype != "application/x-www-form-urlencoded" {
		return data
	}
	return applyFormBlanks(data, nullable, optional)
}

func applyFormBlanks(data map[string]any, nullable, optional []string) map[string]any {
	out := make(map[string]any, len(data))
	for k, v := range data {
		out[k] = v
	}
	for _, name := range nullable {
		if s, ok := out[name].(string); ok && s == "" {
			out[name] = nil
		}
	}
	for _, name := range optional {
		if s, ok := out[name].(string); ok && s == "" {
			delete(out, name)
		}
	}
	return out
}

// UTCISO renders a timestamp the way orjson renders the aware datetime Django gets back from PostgreSQL
// (connection time zone UTC) when a SerializerMethodField returns it as is (not through DRF's DateTimeField):
// "2026-11-30T15:15:03.120000+00:00", the fraction left out when the microseconds are 0.
func UTCISO(t time.Time) string {
	t = t.UTC()
	s := t.Format("2006-01-02T15:04:05")
	if us := t.Nanosecond() / 1000; us != 0 {
		s += fmt.Sprintf(".%06d", us)
	}
	return s + "+00:00"
}
