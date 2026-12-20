package apierror

import "net/http"

type Error struct{ Status int }

var ErrNotImplemented = &Error{Status: http.StatusNotImplemented}

func NotSupported(string) *Error { return &Error{Status: http.StatusNotImplemented} }
