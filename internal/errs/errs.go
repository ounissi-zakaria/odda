package errs

import (
	"errors"
	"fmt"
)

type BrowserOperationError struct{ Msg string }

func (e *BrowserOperationError) Error() string { return e.Msg }

func Browser(format string, args ...any) error {
	return &BrowserOperationError{Msg: fmt.Sprintf(format, args...)}
}

type ToolParamError struct{ Msg string }

func (e *ToolParamError) Error() string { return e.Msg }

func Param(format string, args ...any) error {
	return &ToolParamError{Msg: fmt.Sprintf(format, args...)}
}

func IsAnticipated(err error) bool {
	var be *BrowserOperationError
	var pe *ToolParamError
	return errors.As(err, &be) || errors.As(err, &pe)
}
