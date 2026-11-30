package core

import "strconv"

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// Itoa formats an int64.
func Itoa(n int64) string { return itoa(n) }

// Ptr returns a pointer to v.
func Ptr[T any](v T) *T { return &v }
