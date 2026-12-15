// Package msg marks the backend text that reaches the interface. The English string literal passed to these
// functions is the source text and the key of the server catalogs: scripts/i18n.mjs collects the first argument of
// every call, and the interface translates the finished message by matching it against the catalog's templates.
//
// The first argument must be a single string literal. Text that never reaches the interface (logs, command-line
// output, text compared with other text) stays a plain literal.
package msg

import (
	"errors"
	"fmt"
)

// Errorf formats a message and returns it as an error; %w wraps an error as fmt.Errorf does.
func Errorf(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}

// New returns an error whose text is the message.
func New(text string) error {
	return errors.New(text)
}

// Sprintf formats a message.
func Sprintf(format string, args ...any) string {
	return fmt.Sprintf(format, args...)
}

// T marks a message held as a value: a constant, a struct field, a map value or a wrapper's argument.
func T(text string) string {
	return text
}
