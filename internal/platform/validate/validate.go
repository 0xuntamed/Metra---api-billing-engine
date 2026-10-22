// Package validate holds the input error type and the shared field checks.
package validate

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Error reports a bad input field. The HTTP layer maps it to 400.
type Error struct {
	Field   string
	Message string
}

func (e *Error) Error() string { return e.Field + ": " + e.Message }

// Errorf builds an *Error for field.
func Errorf(field, format string, args ...any) *Error {
	return &Error{Field: field, Message: fmt.Sprintf(format, args...)}
}

// Text checks a required, single-line text value of 1 to maxLen characters.
func Text(field, v string, maxLen int) error {
	if n := utf8.RuneCountInString(v); n == 0 || n > maxLen {
		return Errorf(field, "must be 1 to %d characters", maxLen)
	}
	if strings.IndexFunc(v, unicode.IsControl) >= 0 {
		return Errorf(field, "must not contain control characters")
	}
	return nil
}
