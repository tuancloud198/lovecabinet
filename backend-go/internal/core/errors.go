package core

import (
	"fmt"
	"net/http"
)

// APIError is an error response with DRF's shapes:
//
//	ValidationError("msg")          -> 400 ["msg"]
//	serializer errors               -> 400 {"field": ["msg"], "non_field_errors": ["msg"]}
//	NotFound / PermissionDenied ... -> 4xx {"detail": "msg"}
type APIError struct {
	Status int
	Body   any
	Header http.Header
}

func (e *APIError) Error() string { return fmt.Sprintf("%d %v", e.Status, e.Body) }

// Invalid is DRF's `raise ValidationError('msg')` outside a serializer: 400 with a list of messages.
func Invalid(msg string) *APIError { return &APIError{Status: 400, Body: []string{msg}} }

// FieldErrors is a serializer's errors: 400 {"field": ["msg", ...]}.
func FieldErrors(errs map[string][]string) *APIError { return &APIError{Status: 400, Body: errs} }

// FieldError is one field's error.
func FieldError(field, msg string) *APIError {
	return FieldErrors(map[string][]string{field: {msg}})
}

// NonField is a serializer's validate() error: 400 {"non_field_errors": ["msg"]}.
func NonField(msg string) *APIError { return FieldError("non_field_errors", msg) }

func Detail(status int, msg string) *APIError {
	return &APIError{Status: status, Body: map[string]string{"detail": msg}}
}

// NotFound is DRF's NotFound with a given message (e.g. "Không tìm thấy lời mời.").
func NotFound(msg string) *APIError { return Detail(404, msg) }

// NoMatch is Django's get_object_or_404 as DRF shows it: "No Memory matches the given query."
func NoMatch(model string) *APIError { return Detail(404, "No "+model+" matches the given query.") }

func NotFoundDefault() *APIError     { return Detail(404, "Not found.") }
func Forbidden(msg string) *APIError { return Detail(403, msg) }
func MethodNotAllowed(m string) *APIError {
	return Detail(405, fmt.Sprintf("Method \"%s\" not allowed.", m))
}

func NotAuthenticated() *APIError {
	return &APIError{Status: 401, Body: map[string]string{"detail": "Authentication credentials were not provided."}, Header: http.Header{"Www-Authenticate": {"Token"}}}
}

func AuthFailed(msg string) *APIError {
	return &APIError{Status: 401, Body: map[string]string{"detail": msg}, Header: http.Header{"Www-Authenticate": {"Token"}}}
}

// Errors collects serializer-style field errors in the order found.
type Errors map[string][]string

func (e Errors) Add(field, msg string) { e[field] = append(e[field], msg) }
func (e Errors) Has(field string) bool { return len(e[field]) > 0 }

// Err is nil when there are no errors, else the 400 response.
func (e Errors) Err() error {
	if len(e) == 0 {
		return nil
	}
	return FieldErrors(e)
}
