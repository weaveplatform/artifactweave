package app

import (
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

func register(mux *http.ServeMux) {
	mux.HandleFunc("/xray/", notSupported("Xray"))
}

func registerStubs(mux *http.ServeMux) {
	mux.HandleFunc("/later", handwrittenStub("GET", "/later"))
}

func notSupported(product string) http.HandlerFunc {
	return func(http.ResponseWriter, *http.Request) { _ = apierror.NotSupported(product) }
}

func handwrittenStub(string, string) http.HandlerFunc {
	return func(http.ResponseWriter, *http.Request) { _ = apierror.ErrNotImplemented }
}
