// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/anttikivi/ratatoskr/internal/config"
)

// handlerFunc is an HTTP handler that also receives the data that instrument
// has resolved about the request.
type handlerFunc func(w http.ResponseWriter, r *http.Request, info *requestInfo)

// requestInfo is the data about a request that instrument resolves for the
// handlers.
type requestInfo struct {
	// logger adds the request ID to the messages.
	logger   *slog.Logger
	clientIP netip.Addr
	// proxyHeaderInvalid is true if the request came from a trusted proxy
	// without a valid X-Real-IP header, in which case clientIP is the proxy's
	// address.
	proxyHeaderInvalid bool
}

// statusWriter records the outcome of the response.
type statusWriter struct {
	http.ResponseWriter

	// status is zero until the header has been written.
	status int
	// aborted is true if the handler panicked in a way that prevents sending a
	// complete response.
	aborted bool
}

// WriteHeader implements http.ResponseWriter.
func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}

	w.ResponseWriter.WriteHeader(status)
}

// Write implements http.ResponseWriter.
func (w *statusWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}

	return w.ResponseWriter.Write(data) //nolint:wrapcheck // must behave like the wrapped writer
}

// Unwrap returns the wrapped writer for http.ResponseController.
func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// instrument assigns an ID to each request, resolves the client's address,
// recovers from panics in next, and logs the request when it is done.
func instrument(next handlerFunc, proxies config.TrustedProxies, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := rand.Text()
		clientIP, ok := resolveClientIP(r, proxies)
		info := &requestInfo{
			logger:             logger.With("requestId", id),
			clientIP:           clientIP,
			proxyHeaderInvalid: !ok,
		}
		sw := &statusWriter{ResponseWriter: w, status: 0, aborted: false}

		sw.Header().Set("X-Request-ID", id)

		func(ctx context.Context) {
			defer func() {
				value := recover()
				if value != nil {
					handlePanic(ctx, sw, info.logger, value)
				}
			}()

			next(sw, r, info)
		}(r.Context())

		// Monitoring would otherwise fill the logs. Only GET and HEAD requests
		// succeed on this path.
		level := slog.LevelInfo
		if r.URL.Path == healthPath && sw.status == http.StatusOK {
			level = slog.LevelDebug
		}

		info.logger.Log(
			r.Context(),
			level,
			"request handled",
			"method", r.Method,
			"path", r.URL.Path,
			"status", sw.status,
			"duration", time.Since(start),
			"clientIp", clientIP,
		)

		if sw.aborted {
			// Make net/http close the connection so that the client does not
			// take a partial response for a complete one.
			panic(http.ErrAbortHandler)
		}
	})
}

// handlePanic turns the recovered value of a panic in a handler into a 500
// response. If the header has already been written or the panic asked for it,
// the response is marked as aborted instead.
func handlePanic(ctx context.Context, w *statusWriter, logger *slog.Logger, value any) {
	err, ok := value.(error)
	if ok && errors.Is(err, http.ErrAbortHandler) {
		w.aborted = true

		return
	}

	logger.ErrorContext(
		ctx,
		"recovered from panic",
		"panic", describePanic(value),
		"stack", string(debug.Stack()),
	)

	if w.status != 0 {
		w.aborted = true

		return
	}

	writeError(w, http.StatusInternalServerError)
}

// describePanic returns a description of the recovered value for logging. Only
// the type is given for values other than runtime errors, as the values could
// contain parts of the submitted form.
func describePanic(value any) string {
	err, ok := value.(runtime.Error)
	if ok {
		return err.Error()
	}

	return fmt.Sprintf("value of type %T", value)
}

// resolveClientIP returns the address of the connection or, if it belongs to a
// trusted proxy, the address in the X-Real-IP header. If a trusted proxy does
// not send exactly one valid address, resolveClientIP returns the address of the
// proxy and false.
func resolveClientIP(r *http.Request, proxies config.TrustedProxies) (netip.Addr, bool) {
	// The address is always valid for requests from net/http. The zero value
	// would be handled as one more client.
	addrPort, _ := netip.ParseAddrPort(r.RemoteAddr) //nolint:errcheck // see above

	addr := addrPort.Addr().Unmap()
	if !proxies.Contains(addr) {
		return addr, true
	}

	values := r.Header.Values("X-Real-IP")
	if len(values) != 1 {
		return addr, false
	}

	realIP, err := netip.ParseAddr(values[0])
	if err != nil || realIP.Zone() != "" {
		return addr, false
	}

	return realIP.Unmap(), true
}
