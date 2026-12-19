// Package errors defines the error types shared across layers.
package errors

import "fmt"

// DocmostError is an error reported by the Docmost API (or generated while
// talking to it), carrying the HTTP status and body when available.
type DocmostError struct {
	Message string
	Status  int
	Body    any
}

func (e *DocmostError) Error() string { return e.Message }

// NewDocmostError builds a DocmostError.
func NewDocmostError(message string) *DocmostError { return &DocmostError{Message: message} }

// ConfigError is raised for invalid or missing environment configuration.
type ConfigError struct{ Message string }

func (e *ConfigError) Error() string { return e.Message }

func NewConfigError(format string, args ...any) *ConfigError {
	return &ConfigError{Message: fmt.Sprintf(format, args...)}
}

// VersionError is raised when the Docmost server version is below a hard floor.
type VersionError struct{ Message string }

func (e *VersionError) Error() string { return e.Message }

func NewVersionError(format string, args ...any) *VersionError {
	return &VersionError{Message: fmt.Sprintf(format, args...)}
}

// AsDocmost reports whether err is a *DocmostError and returns it.
func AsDocmost(err error) (*DocmostError, bool) {
	de, ok := err.(*DocmostError)
	return de, ok
}
