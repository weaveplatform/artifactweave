package svc

import (
	"net/http"

	apix "github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

type Server struct{}

// Create refuses through an aliased import, twice: one site.
func (s *Server) Create() error {
	if s == nil {
		return apix.ErrNotImplemented
	}
	return apix.ErrNotImplemented
}

// List answers; it is not a site.
func (s *Server) List() int { return http.StatusOK }

// Mount refuses inside a function literal: the site is Mount.
func Mount(mux *http.ServeMux) {
	mux.HandleFunc("/x", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotImplemented)
	})
}
