package svc

import "net/http"

// statuses is a package-level declaration: the site is the file's package.
var statuses = map[string]int{"later": http.StatusNotImplemented}

var other = http.StatusNotImplemented
