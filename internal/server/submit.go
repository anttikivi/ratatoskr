// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/anttikivi/ratatoskr/internal/config"
)

const tokenHeader = "X-Ratatoskr-Token" //nolint:gosec // name of the header, not a token

var (
	// ErrDiscarded is returned by a Submitter if it deliberately did not send
	// the submission because of a honeypot member. The server responds as if it
	// had been sent, as bots must not find out.
	ErrDiscarded = errors.New("discarded because of the honeypot")
	// ErrInvalidPayload is returned by a Submitter if the body is not a valid
	// submission to the endpoint. The server responds to it with 400.
	ErrInvalidPayload = errors.New("invalid payload")
	// ErrDelivery is returned by a Submitter if the email could not be
	// delivered to the SMTP server, for example because the connection failed
	// or timed out or the server rejected the message. The server responds to
	// it with 502.
	ErrDelivery = errors.New("failed to deliver the email")
)

// Submitter validates submissions and sends them as emails.
type Submitter interface {
	// Submit handles a submission to the endpoint with the given name. The body
	// is the raw request body. It is within the size limit but otherwise
	// unchecked, and it may be empty. The endpoint is shared by all requests
	// and must not be modified.
	//
	// Submit must return nil only if the submission was sent. The server
	// recognizes errors that wrap ErrDiscarded, ErrInvalidPayload, or
	// ErrDelivery and responds to all others with 500. Returned errors are
	// logged, so they must not contain submitted values.
	//
	// The context is canceled if the client closes the connection. That must
	// not stop the sending of a valid submission. The server waits for Submit
	// to return even then, also when shutting down. The context has no
	// deadline, so Submit must limit its own duration to the SMTP timeout. It
	// may be called concurrently.
	Submit(ctx context.Context, name string, endpoint *config.Endpoint, body []byte) error
}

// submitHandler checks the requests to one endpoint and passes the accepted
// ones to the submitter.
type submitHandler struct {
	submitter    Submitter
	endpoint     *config.Endpoint
	limiter      *rateLimiter
	name         string
	bodyMaxBytes int64
	tokenHash    [sha256.Size]byte
}

func newSubmitHandler(
	name string,
	endpoint *config.Endpoint,
	cfg *config.Config,
	submitter Submitter,
) *submitHandler {
	limit := cfg.RateLimit
	if endpoint.RateLimit != nil {
		limit = *endpoint.RateLimit
	}

	bodyMaxBytes := cfg.BodyMaxBytes
	if endpoint.BodyMaxBytes != nil {
		bodyMaxBytes = *endpoint.BodyMaxBytes
	}

	return &submitHandler{
		submitter:    submitter,
		endpoint:     endpoint,
		limiter:      newRateLimiter(limit.PerIPPerEndpoint, time.Duration(limit.Window)),
		name:         name,
		bodyMaxBytes: bodyMaxBytes,
		tokenHash:    sha256.Sum256([]byte(endpoint.Token)),
	}
}

// handle responds to a request to the endpoint.
func (h *submitHandler) handle(w http.ResponseWriter, r *http.Request, info *requestInfo) {
	header := w.Header()

	// All responses depend on the origin, including the ones that reject it.
	header.Add("Vary", "Origin")

	origin := r.Header.Get("Origin")

	allowed := slices.Contains(h.endpoint.AllowedOrigins, origin)
	if allowed {
		header.Set("Access-Control-Allow-Origin", origin)
	}

	if r.Method != http.MethodPost && r.Method != http.MethodOptions {
		header.Set("Allow", "OPTIONS, POST")
		writeError(w, http.StatusMethodNotAllowed)

		return
	}

	if !allowed {
		writeError(w, http.StatusForbidden)

		return
	}

	if r.Method == http.MethodOptions {
		header.Set("Access-Control-Allow-Methods", http.MethodPost)
		header.Set("Access-Control-Allow-Headers", "Content-Type, "+tokenHeader)
		w.WriteHeader(http.StatusNoContent)

		return
	}

	h.handleSubmission(w, r, info)
}

// handleSubmission does the rest of the checks for a submission from an allowed
// origin. The rate limit comes before the token to slow down guessing it.
func (h *submitHandler) handleSubmission(w http.ResponseWriter, r *http.Request, info *requestInfo) {
	if info.proxyHeaderInvalid {
		info.logger.WarnContext(
			r.Context(),
			"trusted proxy sent no valid X-Real-IP header, using its own address for rate limiting",
			"proxyIp", info.clientIP,
		)
	}

	retryAfter, ok := h.limiter.allow(info.clientIP)
	if !ok {
		// Round up so that the client does not retry too early.
		seconds := int64((retryAfter + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
		writeError(w, http.StatusTooManyRequests)

		return
	}

	if !h.validToken(r.Header.Get(tokenHeader)) {
		// HTTP requires a challenge with this status. Browsers ignore schemes
		// they do not know.
		w.Header().Set("WWW-Authenticate", tokenHeader)
		writeError(w, http.StatusUnauthorized)

		return
	}

	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType)

		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(unwrapWriter(w), r.Body, h.bodyMaxBytes))
	if err != nil {
		writeError(w, bodyErrorStatus(err))

		return
	}

	err = h.submitter.Submit(r.Context(), h.name, h.endpoint, body)
	finish(r.Context(), w, info.logger.With("endpoint", h.name), err)
}

// finish logs the outcome of a submission and responds to it. The error is the
// one from the submitter.
func finish(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, err error) {
	if err == nil || errors.Is(err, ErrDiscarded) {
		if err == nil {
			logger.InfoContext(ctx, "submission sent")
		} else {
			logger.InfoContext(ctx, "submission discarded because of the honeypot")
		}

		// The sites clear their forms only on this status.
		w.WriteHeader(http.StatusResetContent)

		return
	}

	status := submitErrorStatus(err)

	level := slog.LevelError
	if status == http.StatusBadRequest {
		level = slog.LevelInfo
	}

	logger.Log(ctx, level, "submission failed", "error", err)
	writeError(w, status)
}

// validToken compares hashes, as comparing the tokens directly in constant time
// would still reveal the length of the configured one.
func (h *submitHandler) validToken(token string) bool {
	hash := sha256.Sum256([]byte(token))

	return subtle.ConstantTimeCompare(hash[:], h.tokenHash[:]) == 1
}

// unwrapWriter returns the original writer from net/http. MaxBytesReader needs
// it for closing the connection so that the client can read the response, but
// does not look for it behind other writers. Otherwise, the connection could be
// reset while the client is still sending the body.
func unwrapWriter(w http.ResponseWriter) http.ResponseWriter {
	for {
		wrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return w
		}

		w = wrapper.Unwrap()
	}
}

// submitErrorStatus returns the status for an error from the submitter.
func submitErrorStatus(err error) int {
	switch {
	case errors.Is(err, ErrInvalidPayload):
		return http.StatusBadRequest
	case errors.Is(err, ErrDelivery):
		return http.StatusBadGateway
	default:
		return http.StatusInternalServerError
	}
}

// bodyErrorStatus returns the status for an error from reading the body.
func bodyErrorStatus(err error) int {
	_, tooLarge := errors.AsType[*http.MaxBytesError](err)

	switch {
	case tooLarge:
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, os.ErrDeadlineExceeded):
		return http.StatusRequestTimeout
	default:
		return http.StatusBadRequest
	}
}
