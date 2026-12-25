// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

// Package server contains the functional server of Ratatoskr.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/anttikivi/ratatoskr/internal/config"
)

const (
	healthPath   = "/health"
	submitPrefix = "/v1/submit/"
)

const (
	readHeaderTimeout = 5 * time.Second
	// readTimeout covers reading the whole request, including the headers.
	readTimeout = 10 * time.Second
	// idleTimeout is longer than the 60 seconds that nginx keeps idle upstream
	// connections by default, so that nginx does not reuse a connection that
	// this server is about to close.
	idleTimeout = 2 * time.Minute
	// responseMargin is the time left for everything else than reading the
	// request and sending the email.
	responseMargin = 5 * time.Second
)

// Server contains the server's data and pointers to the server implementations.
type Server struct {
	HTTPServer *http.Server
	logger     *slog.Logger
}

// New creates a server for the endpoints in cfg, which must come from
// config.Load. The server passes the submissions it accepts to submitter.
func New(cfg *config.Config, submitter Submitter, logger *slog.Logger) *Server {
	routes := map[string]handlerFunc{healthPath: handleHealth}

	for name := range cfg.Endpoints {
		endpoint := cfg.Endpoints[name]
		routes[submitPrefix+name] = newSubmitHandler(name, &endpoint, cfg, submitter).handle
	}

	return &Server{
		HTTPServer: &http.Server{ //nolint:exhaustruct_v5 // use defaults
			Addr:              cfg.HTTPAddress,
			Handler:           instrument(route(routes), cfg.TrustedProxies, logger),
			ReadHeaderTimeout: readHeaderTimeout,
			ReadTimeout:       readTimeout,
			// The emails are sent during the request. The write timeout starts
			// when the headers have been read, so it also includes reading the
			// body.
			WriteTimeout: readTimeout + time.Duration(cfg.SMTP.Timeout) + responseMargin,
			IdleTimeout:  idleTimeout,
			ErrorLog:     slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
			// Let "OPTIONS *" through to the handler like any other unknown
			// path.
			DisableGeneralOptionsHandler: true,
		},
		logger: logger,
	}
}

// Run listens on the configured address and serves requests until Shutdown is
// called or the server fails. It returns nil after Shutdown, possibly before
// the requests in progress have finished. Canceling ctx does not stop the
// server.
func (s *Server) Run(ctx context.Context) error {
	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(ctx, "tcp", s.HTTPServer.Addr)
	if err != nil {
		return fmt.Errorf("failed to listen for HTTP: %w", err)
	}

	s.logger.InfoContext(ctx, "listening for HTTP", "address", listener.Addr().String())

	err = s.HTTPServer.Serve(listener)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("failed to serve HTTP: %w", err)
	}

	return nil
}

// Shutdown stops accepting new requests and waits for the requests in progress
// to finish until ctx is done.
func (s *Server) Shutdown(ctx context.Context) error {
	err := s.HTTPServer.Shutdown(ctx)
	if err != nil {
		return fmt.Errorf("failed to shut down the HTTP server: %w", err)
	}

	return nil
}

// ShutdownTimeout returns the time that Shutdown should be given so that a
// request that has just started can still be read, sent as an email, and
// answered.
func (s *Server) ShutdownTimeout() time.Duration {
	return s.HTTPServer.WriteTimeout
}

// route calls the handler for the exact path of the request. Unlike
// http.ServeMux, it does not redirect paths such as "//health".
func route(routes map[string]handlerFunc) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request, info *requestInfo) {
		handler, ok := routes[r.URL.Path]
		if !ok {
			writeError(w, http.StatusNotFound)

			return
		}

		handler(w, r, info)
	}
}

func handleHealth(w http.ResponseWriter, r *http.Request, _ *requestInfo) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed)

		return
	}

	w.WriteHeader(http.StatusOK)
}

// writeError responds with the status and its standard text.
func writeError(w http.ResponseWriter, status int) {
	http.Error(w, http.StatusText(status), status)
}
