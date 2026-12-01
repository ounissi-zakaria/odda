package errs

import (
	"errors"
	"fmt"
)

// BrowserOperationError is an anticipated failure of a browser or tab
// operation; its message reaches the agent verbatim as a tool error.
type BrowserOperationError struct{ Msg string }

func (e *BrowserOperationError) Error() string { return e.Msg }

func Browser(format string, args ...any) error {
	return &BrowserOperationError{Msg: fmt.Sprintf(format, args...)}
}

// ToolParamError is a rejected tool parameter; its message reaches the
// agent verbatim as a tool error.
type ToolParamError struct{ Msg string }

func (e *ToolParamError) Error() string { return e.Msg }

func Param(format string, args ...any) error {
	return &ToolParamError{Msg: fmt.Sprintf(format, args...)}
}

// IsAnticipated reports whether err is one of the error kinds a tool
// handler converts into a tool error instead of crashing.
func IsAnticipated(err error) bool {
	var be *BrowserOperationError
	var pe *ToolParamError
	return errors.As(err, &be) || errors.As(err, &pe)
}
