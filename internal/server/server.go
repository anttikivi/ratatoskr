// Package server contains the functional server of Ratatoskr.
package server

import (
	"context"
	"net/http"

	"github.com/anttikivi/ratatoskr/internal/config"
)

// Server contains the server's data and pointers to the server implementations.
type Server struct {
	HTTPServer *http.Server
}

func New(_ *config.Config) (*Server, error) {
	return &Server{&http.Server{}}, nil
}

func (s *Server) Run() error {
	return nil
}

func (s *Server) Shutdown(_ context.Context) error {
	return nil
}
