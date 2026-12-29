package shop

import (
	"errors"
	"fmt"
)

// ErrInvalidText means text that can't be stored, such as a zero character.
var ErrInvalidText = errors.New("text contains characters that are not allowed")

// Problems collects one message per field.
type Problems map[string]string

func (p Problems) Check(ok bool, field, message string) {
	if _, exists := p[field]; !ok && !exists { // keep the first message
		p[field] = message
	}
}

func (p Problems) Err() error {
	if len(p) == 0 {
		return nil // a real nil, not an empty map
	}
	return &InvalidError{Fields: p}
}

// InvalidError says which fields break our rules, and why.
type InvalidError struct{ Fields map[string]string }

func (e *InvalidError) Error() string { return fmt.Sprintf("invalid fields: %v", e.Fields) }
