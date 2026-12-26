// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package server //nolint:testpackage // exercise the handlers directly

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/anttikivi/ratatoskr/internal/config"
)

const (
	testOrigin      = "https://example.com"
	testToken       = "contact-token"
	testBody        = `{"message":"form-content"}`
	testContactPath = "/v1/submit/contact"
	testRentalPath  = "/v1/submit/rental"
	testClient      = "192.0.2.1:1234"
	testClientIP    = "192.0.2.1"
	testProxy       = "127.0.0.1:1234"
	testProxyIP     = "127.0.0.1"
	testRealIP      = "198.51.100.1"

	originHeader      = "Origin"
	realIPHeader      = "X-Real-IP"
	contentTypeHeader = "Content-Type"
	allowOriginHeader = "Access-Control-Allow-Origin"
)

var errTest = errors.New("test error")

type contextKey struct{}

// submitterFunc is a Submitter that calls itself.
type submitterFunc func(ctx context.Context, name string, endpoint *config.Endpoint, body []byte) error

func (f submitterFunc) Submit(ctx context.Context, name string, endpoint *config.Endpoint, body []byte) error {
	return f(ctx, name, endpoint, body)
}

func acceptAll(context.Context, string, *config.Endpoint, []byte) error {
	return nil
}

// testConfig returns a config with the endpoint "contact", which uses the global
// limits, and "rental", which has its own.
//
//nolint:exhaustruct_v5 // the server does not use the other settings
func testConfig() *config.Config {
	rentalBodyMaxBytes := int64(100)

	return &config.Config{
		HTTPAddress:    "127.0.0.1:0",
		TrustedProxies: config.TrustedProxies{netip.MustParsePrefix("127.0.0.1/32")},
		RateLimit:      config.RateLimit{PerIPPerEndpoint: 3, Window: config.Duration(time.Minute)},
		BodyMaxBytes:   50,
		SMTP:           &config.SMTP{Timeout: config.Duration(30 * time.Second)},
		Endpoints: map[string]config.Endpoint{
			"contact": {
				Token:          testToken,
				AllowedOrigins: []string{"https://www.example.com", testOrigin},
			},
			"rental": {
				Token:          "rental-token",
				AllowedOrigins: []string{"https://rental.example.com"},
				BodyMaxBytes:   &rentalBodyMaxBytes,
				RateLimit:      &config.RateLimit{PerIPPerEndpoint: 1, Window: config.Duration(time.Hour)},
			},
		},
	}
}

func newTestHandler(submit submitterFunc) http.Handler {
	return New(testConfig(), submit, slog.New(slog.DiscardHandler)).HTTPServer.Handler
}

// newSubmission returns a request that the endpoint "contact" accepts.
func newSubmission(t *testing.T) *http.Request {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, testContactPath, strings.NewReader(testBody))
	r.RemoteAddr = testClient
	r.Header.Set(originHeader, testOrigin)
	r.Header.Set(tokenHeader, testToken)
	r.Header.Set(contentTypeHeader, "application/json")

	return r
}

// setBody replaces the body with one of the given size.
func setBody(r *http.Request, size int) {
	r.Body = io.NopCloser(strings.NewReader(strings.Repeat("x", size)))
}

func do(handler http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	return w
}

func expectStatus(t *testing.T, w *httptest.ResponseRecorder, want int) {
	t.Helper()

	if w.Code != want {
		t.Errorf("expected status %d, got %d", want, w.Code)
	}
}

// expectCORS checks that the site's JavaScript can read the response.
func expectCORS(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()

	if got := w.Header().Get(allowOriginHeader); got != testOrigin {
		t.Errorf("unexpected allowed origin %q", got)
	}

	expectVary(t, w)
}

func expectVary(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()

	if got := w.Header().Values("Vary"); !slices.Equal(got, []string{originHeader}) {
		t.Errorf("unexpected Vary header: %q", got)
	}
}

func TestSubmissionAccepted(t *testing.T) {
	t.Parallel()

	calls := 0
	handler := newTestHandler(func(ctx context.Context, name string, endpoint *config.Endpoint, body []byte) error {
		calls++

		if ctx.Value(contextKey{}) != "value" {
			t.Error("the context does not come from the request")
		}

		if name != "contact" || endpoint.Token != testToken || string(body) != testBody {
			t.Errorf("unexpected submission to %q: %q", name, body)
		}

		return nil
	})

	r := newSubmission(t)
	w := do(handler, r.WithContext(context.WithValue(r.Context(), contextKey{}, "value")))

	expectStatus(t, w, http.StatusResetContent)
	expectCORS(t, w)

	if w.Body.Len() != 0 {
		t.Errorf("unexpected body %q", w.Body)
	}

	if calls != 1 {
		t.Errorf("expected 1 submission, got %d", calls)
	}
}

func TestRequestsNotSubmitted(t *testing.T) {
	t.Parallel()

	set := func(key, value string) func(r *http.Request) {
		return func(r *http.Request) { r.Header.Set(key, value) }
	}
	del := func(key string) func(r *http.Request) {
		return func(r *http.Request) { r.Header.Del(key) }
	}
	path := func(method, path string) func(r *http.Request) {
		return func(r *http.Request) { r.Method, r.URL.Path = method, path }
	}
	body := func(reader io.Reader) func(r *http.Request) {
		return func(r *http.Request) { r.Body = io.NopCloser(reader) }
	}

	// The cases that break several checks show which check comes first.
	tests := map[string]struct {
		change func(r *http.Request)
		status int
		cors   bool
	}{
		"health":               {path(http.MethodGet, healthPath), http.StatusOK, false},
		"health with POST":     {path(http.MethodPost, healthPath), http.StatusMethodNotAllowed, false},
		"root":                 {path(http.MethodPost, "/"), http.StatusNotFound, false},
		"unclean path":         {path(http.MethodPost, "/"+testContactPath), http.StatusNotFound, false},
		"path below endpoint":  {path(http.MethodPost, testContactPath+"/"), http.StatusNotFound, false},
		"unknown endpoint":     {path(http.MethodPost, submitPrefix+"other"), http.StatusNotFound, false},
		"unknown preflight":    {path(http.MethodOptions, submitPrefix), http.StatusNotFound, false},
		"GET":                  {path(http.MethodGet, testContactPath), http.StatusMethodNotAllowed, true},
		"missing origin":       {del(originHeader), http.StatusForbidden, false},
		"null origin":          {set(originHeader, "null"), http.StatusForbidden, false},
		"other scheme":         {set(originHeader, "http://example.com"), http.StatusForbidden, false},
		"origin of other site": {path(http.MethodPost, testRentalPath), http.StatusForbidden, false},
		"missing token":        {del(tokenHeader), http.StatusUnauthorized, true},
		"wrong token":          {set(tokenHeader, testToken+"x"), http.StatusUnauthorized, true},
		"token of other site":  {set(tokenHeader, "rental-token"), http.StatusUnauthorized, true},
		"missing content type": {del(contentTypeHeader), http.StatusUnsupportedMediaType, true},
		"other content type":   {set(contentTypeHeader, "text/plain"), http.StatusUnsupportedMediaType, true},
		"body too large": {
			body(strings.NewReader(strings.Repeat("x", 51))), http.StatusRequestEntityTooLarge, true,
		},
		"failing body": {body(iotest.ErrReader(errTest)), http.StatusBadRequest, true},
		"body timeout": {body(iotest.ErrReader(os.ErrDeadlineExceeded)), http.StatusRequestTimeout, true},
		"origin before token": {
			func(r *http.Request) { r.Header = http.Header{} }, http.StatusForbidden, false,
		},
		"token before content type": {
			func(r *http.Request) { r.Header = http.Header{originHeader: {testOrigin}} }, http.StatusUnauthorized, true,
		},
		"content type before size": {
			func(r *http.Request) { r.Header.Del(contentTypeHeader); setBody(r, 51) },
			http.StatusUnsupportedMediaType, true,
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			handler := newTestHandler(func(context.Context, string, *config.Endpoint, []byte) error {
				t.Error("the request was submitted")

				return nil
			})

			r := newSubmission(t)
			test.change(r)

			w := do(handler, r)

			expectStatus(t, w, test.status)

			if test.cors {
				expectCORS(t, w)
			} else if w.Header().Get(allowOriginHeader) != "" {
				t.Error("a response without an accepted origin has CORS headers")
			}

			if test.status == http.StatusForbidden {
				expectVary(t, w)
			}

			if (test.status == http.StatusMethodNotAllowed) != (w.Header().Get("Allow") != "") {
				t.Errorf("unexpected Allow header %q", w.Header().Get("Allow"))
			}
		})
	}
}

func TestContentTypeParameters(t *testing.T) {
	t.Parallel()

	r := newSubmission(t)
	r.Header.Set(contentTypeHeader, "Application/JSON; charset=utf-8")

	expectStatus(t, do(newTestHandler(acceptAll), r), http.StatusResetContent)
}

func TestBodyMaxBytes(t *testing.T) {
	t.Parallel()

	handler := newTestHandler(acceptAll)

	r := newSubmission(t)
	setBody(r, 50)
	expectStatus(t, do(handler, r), http.StatusResetContent)

	// The endpoint's own limit is higher than the global one.
	for size, status := range map[int]int{100: http.StatusResetContent, 101: http.StatusRequestEntityTooLarge} {
		r = newRentalSubmission(t)
		r.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", size)
		setBody(r, size)
		expectStatus(t, do(handler, r), status)
	}
}

// The client must get the whole response even if it has sent much more than the
// server reads. Like nginx by default, it asks to close the connection, in
// which case net/http does not read the rest of the body.
func TestTooLargeBodyDoesNotResetConnection(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(newTestHandler(acceptAll))
	defer srv.Close()

	var dialer net.Dialer

	conn, err := dialer.DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	defer conn.Close()

	r := newSubmission(t)
	r.Close = true
	r.ContentLength = 20_000
	setBody(r, int(r.ContentLength))

	err = r.Write(conn)
	if err != nil {
		t.Fatal(err)
	}

	response, err := io.ReadAll(conn)
	if err != nil {
		t.Errorf("the connection was not closed cleanly: %v", err)
	}

	if !strings.HasPrefix(string(response), "HTTP/1.1 413 ") {
		t.Errorf("unexpected response: %s", response)
	}
}

// newRentalSubmission returns a request that the endpoint "rental" accepts.
func newRentalSubmission(t *testing.T) *http.Request {
	t.Helper()

	r := newSubmission(t)
	r.URL.Path = testRentalPath
	r.Header.Set(originHeader, "https://rental.example.com")
	r.Header.Set(tokenHeader, "rental-token")

	return r
}

func TestPreflight(t *testing.T) {
	t.Parallel()

	handler := newTestHandler(acceptAll)

	newPreflight := func(origin string) *http.Request {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodOptions, testContactPath, http.NoBody)
		r.RemoteAddr = testClient
		r.Header.Set(originHeader, origin)
		r.Header.Set("Access-Control-Request-Method", http.MethodPost)
		r.Header.Set("Access-Control-Request-Headers", "content-type,x-ratatoskr-token")

		return r
	}

	// Send more than the rate limit allows.
	for range 5 {
		w := do(handler, newPreflight(testOrigin))

		expectStatus(t, w, http.StatusNoContent)
		expectCORS(t, w)

		if got := w.Header().Get("Access-Control-Allow-Methods"); got != http.MethodPost {
			t.Errorf("unexpected allowed methods %q", got)
		}

		if got := w.Header().Get("Access-Control-Allow-Headers"); got != "Content-Type, X-Ratatoskr-Token" {
			t.Errorf("unexpected allowed headers %q", got)
		}
	}

	w := do(handler, newPreflight("https://evil.example"))
	expectStatus(t, w, http.StatusForbidden)
	expectVary(t, w)

	if w.Header().Get(allowOriginHeader) != "" {
		t.Error("a rejected preflight has CORS headers")
	}

	expectStatus(t, do(handler, newSubmission(t)), http.StatusResetContent)
}

func TestRateLimit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		handler := newTestHandler(acceptAll)

		// Requests rejected for their origin must not count.
		for range 5 {
			r := newSubmission(t)
			r.Header.Del(originHeader)
			expectStatus(t, do(handler, r), http.StatusForbidden)
		}

		// Requests with a wrong token must count, and the limit must also hide
		// whether the token is right.
		for i, status := range []int{401, 401, 401, 429} {
			r := newSubmission(t)
			r.Header.Set(tokenHeader, "guess"+strconv.Itoa(i))
			expectStatus(t, do(handler, r), status)
		}

		time.Sleep(500 * time.Millisecond)

		w := do(handler, newSubmission(t))
		expectStatus(t, w, http.StatusTooManyRequests)
		expectCORS(t, w)

		// The remaining 59.5 seconds are rounded up.
		if got := w.Header().Get("Retry-After"); got != "60" {
			t.Errorf("unexpected Retry-After %q", got)
		}

		// The other endpoint has its own count and limit.
		expectStatus(t, do(handler, newRentalSubmission(t)), http.StatusResetContent)
		expectStatus(t, do(handler, newRentalSubmission(t)), http.StatusTooManyRequests)

		r := newSubmission(t)
		r.Method, r.URL.Path = http.MethodGet, healthPath
		expectStatus(t, do(handler, r), http.StatusOK)

		time.Sleep(time.Minute)

		expectStatus(t, do(handler, newSubmission(t)), http.StatusResetContent)
		expectStatus(t, do(handler, newRentalSubmission(t)), http.StatusTooManyRequests)
	})
}

func TestRateLimitUsesClientIP(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		remoteAddr string
		realIP     string
		status     int
	}{
		"spoofed by untrusted client": {testClient, "198.51.100.%d", http.StatusTooManyRequests},
		"set by trusted proxy":        {testProxy, "198.51.100.%d", http.StatusResetContent},
		"invalid from trusted proxy":  {testProxy, "client-%d", http.StatusTooManyRequests},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			handler := newTestHandler(acceptAll)

			var w *httptest.ResponseRecorder

			for i := range 4 {
				r := newSubmission(t)
				r.RemoteAddr = test.remoteAddr
				r.Header.Set(realIPHeader, fmt.Sprintf(test.realIP, i))

				w = do(handler, r)
			}

			expectStatus(t, w, test.status)
		})
	}
}

func TestResolveClientIP(t *testing.T) {
	t.Parallel()

	proxies := config.TrustedProxies{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")}

	tests := map[string]struct {
		remoteAddr string
		want       string
		realIP     []string
		ok         bool
	}{
		"direct":                {testClient, testClientIP, nil, true},
		"direct mapped":         {"[::ffff:192.0.2.1]:1234", testClientIP, nil, true},
		"untrusted with header": {testClient, testClientIP, []string{testRealIP}, true},
		"proxy":                 {testProxy, testRealIP, []string{testRealIP}, true},
		"proxy mapped":          {"[::ffff:127.0.0.1]:1234", testRealIP, []string{"::ffff:198.51.100.1"}, true},
		"proxy IPv6":            {"[::1]:1234", "2001:db8::1", []string{"2001:DB8:0::1"}, true},
		"proxy without header":  {testProxy, testProxyIP, nil, false},
		"proxy with empty":      {testProxy, testProxyIP, []string{""}, false},
		"proxy with port":       {testProxy, testProxyIP, []string{"198.51.100.1:80"}, false},
		"proxy with list":       {testProxy, testProxyIP, []string{"198.51.100.1, 198.51.100.2"}, false},
		"proxy with two":        {testProxy, testProxyIP, []string{testRealIP, "198.51.100.2"}, false},
		"proxy with zone":       {testProxy, testProxyIP, []string{"fe80::1%eth0"}, false},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, testContactPath, http.NoBody)
			r.RemoteAddr = test.remoteAddr

			for _, value := range test.realIP {
				r.Header.Add(realIPHeader, value)
			}

			got, ok := resolveClientIP(r, proxies)
			if got.String() != test.want || ok != test.ok {
				t.Errorf("expected %s, %v, got %s, %v", test.want, test.ok, got, ok)
			}
		})
	}
}

func TestSubmitterErrors(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err    error
		status int
	}{
		"invalid":  {fmt.Errorf("%w: missing member", ErrInvalidPayload), http.StatusBadRequest},
		"delivery": {fmt.Errorf("%w: %w", ErrDelivery, errTest), http.StatusBadGateway},
		"internal": {errTest, http.StatusInternalServerError},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := do(newTestHandler(func(context.Context, string, *config.Endpoint, []byte) error {
				return test.err
			}), newSubmission(t))

			expectStatus(t, w, test.status)
			expectCORS(t, w)
		})
	}
}

func TestSubmissionLog(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err    error
		want   string
		status int
	}{
		"sent": {nil, `level=INFO msg="submission sent"`, http.StatusResetContent},
		"discarded": {
			fmt.Errorf("test: %w", ErrDiscarded),
			`level=INFO msg="submission discarded because of the honeypot"`,
			http.StatusResetContent,
		},
		"invalid":  {ErrInvalidPayload, `level=INFO msg="submission failed"`, http.StatusBadRequest},
		"delivery": {ErrDelivery, `level=ERROR msg="submission failed"`, http.StatusBadGateway},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var logs bytes.Buffer

			w := do(New(
				testConfig(),
				submitterFunc(func(context.Context, string, *config.Endpoint, []byte) error { return test.err }),
				slog.New(slog.NewTextHandler(&logs, nil)),
			).HTTPServer.Handler, newSubmission(t))

			expectStatus(t, w, test.status)

			want := test.want + " requestId=" + w.Header().Get("X-Request-ID") + " endpoint=contact"
			if strings.Count(logs.String(), "submission ") != 1 || !strings.Contains(logs.String(), want) {
				t.Errorf("expected only %q about the submission: %s", want, &logs)
			}
		})
	}
}

func TestPanicRecovery(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	handler := New(
		testConfig(),
		submitterFunc(func(_ context.Context, _ string, _ *config.Endpoint, body []byte) error {
			panic(string(body))
		}),
		slog.New(slog.NewTextHandler(&logs, nil)),
	).HTTPServer.Handler

	w := do(handler, newSubmission(t))

	expectStatus(t, w, http.StatusInternalServerError)
	expectCORS(t, w)

	if !strings.Contains(logs.String(), "recovered from panic") || !strings.Contains(logs.String(), "status=500") {
		t.Errorf("the panic was not logged: %s", &logs)
	}

	if strings.Contains(logs.String(), "form-content") {
		t.Errorf("the log contains form contents: %s", &logs)
	}
}

func TestPanicAfterHeaderAbortsResponse(t *testing.T) {
	t.Parallel()

	handler := instrument(func(w http.ResponseWriter, _ *http.Request, _ *requestInfo) {
		w.WriteHeader(http.StatusOK)
		panic("test")
	}, nil, slog.New(slog.DiscardHandler))

	defer func() {
		err, ok := recover().(error)
		if !ok || !errors.Is(err, http.ErrAbortHandler) {
			t.Errorf("unexpected panic value: %v", err)
		}
	}()

	do(handler, newSubmission(t))
	t.Error("the response was not aborted")
}

func TestRequestLog(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{ //nolint:exhaustruct_v5 // use defaults
		Level: slog.LevelDebug,
	}))
	handler := New(testConfig(), submitterFunc(acceptAll), logger).HTTPServer.Handler

	accepted := newSubmission(t)
	accepted.RemoteAddr = testProxy
	accepted.URL.RawQuery = "secret-query"
	accepted.Header.Set(realIPHeader, testRealIP)
	accepted.Header.Set("X-Other", "secret-header")

	first := do(handler, accepted).Header().Get("X-Request-ID")

	for _, want := range []string{
		"requestId=" + first, "method=POST", "path=" + testContactPath, "status=205", "duration=",
		"clientIp=" + testRealIP,
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log does not contain %q: %s", want, &logs)
		}
	}

	rejected := newSubmission(t)
	rejected.RemoteAddr = testProxy
	rejected.Header.Set(realIPHeader, "secret-address")
	rejected.Header.Set(tokenHeader, "secret-guess")

	second := do(handler, rejected).Header().Get("X-Request-ID")
	if first == "" || second == "" || first == second {
		t.Errorf("the request IDs are not unique: %q, %q", first, second)
	}

	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("the log has no warning about the missing client address: %s", &logs)
	}

	for _, secret := range []string{testToken, "form-content", "secret-"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("the log contains %q: %s", secret, &logs)
		}
	}
}

func TestRequestLogLevel(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		method string
		path   string
		want   slog.Level
	}{
		"health":              {http.MethodGet, healthPath, slog.LevelDebug},
		"health with HEAD":    {http.MethodHead, healthPath, slog.LevelDebug},
		"health with POST":    {http.MethodPost, healthPath, slog.LevelInfo},
		"health with OPTIONS": {http.MethodOptions, healthPath, slog.LevelInfo},
		"unknown path":        {http.MethodGet, healthPath + "/", slog.LevelInfo},
		"submission":          {http.MethodPost, testContactPath, slog.LevelInfo},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var logs bytes.Buffer

			logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{ //nolint:exhaustruct_v5 // use defaults
				Level: slog.LevelDebug,
			}))

			r := newSubmission(t)
			r.Method, r.URL.Path = test.method, test.path
			do(New(testConfig(), submitterFunc(acceptAll), logger).HTTPServer.Handler, r)

			want := "level=" + test.want.String() + ` msg="request handled"`
			if !strings.Contains(logs.String(), want) {
				t.Errorf("expected %q in the log: %s", want, &logs)
			}
		})
	}
}

func TestTimeouts(t *testing.T) {
	t.Parallel()

	srv := New(testConfig(), submitterFunc(acceptAll), slog.New(slog.DiscardHandler))
	httpServer := srv.HTTPServer

	if httpServer.ReadHeaderTimeout <= 0 || httpServer.ReadTimeout <= 0 || httpServer.IdleTimeout <= 0 {
		t.Error("the timeouts are not set")
	}

	// The SMTP timeout in the config is 30 seconds.
	if want := httpServer.ReadTimeout + 30*time.Second; httpServer.WriteTimeout <= want ||
		srv.ShutdownTimeout() <= want {
		t.Errorf("the write timeout %v or shutdown timeout %v leaves no room for sending the email",
			httpServer.WriteTimeout, srv.ShutdownTimeout())
	}
}

func TestRunAddressInUse(t *testing.T) {
	t.Parallel()

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	defer listener.Close()

	cfg := testConfig()
	cfg.HTTPAddress = listener.Addr().String()

	err = New(cfg, submitterFunc(acceptAll), slog.New(slog.DiscardHandler)).Run(t.Context())
	if err == nil {
		t.Error("expected an error when the address is in use")
	}
}

func TestShutdownWaitsForSubmission(t *testing.T) {
	t.Parallel()

	addrCh := make(chan string, 1)
	submitting := make(chan struct{})
	shuttingDown := make(chan struct{})

	srv := New(testConfig(), submitterFunc(func(ctx context.Context, _ string, _ *config.Endpoint, _ []byte) error {
		close(submitting)
		<-shuttingDown

		return ctx.Err()
	}), slog.New(slog.DiscardHandler))
	srv.HTTPServer.BaseContext = func(listener net.Listener) context.Context {
		addrCh <- listener.Addr().String()

		return context.Background()
	}
	srv.HTTPServer.RegisterOnShutdown(func() { close(shuttingDown) })

	runErr := make(chan error, 1)

	go func() { runErr <- srv.Run(t.Context()) }()

	r := newSubmission(t)
	r.RequestURI = ""
	r.URL.Scheme = "http"

	select {
	case r.URL.Host = <-addrCh:
	case err := <-runErr:
		t.Fatalf("the server did not start: %v", err)
	}

	status := make(chan int, 1)

	go func() {
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Error(err)
			close(submitting)

			return
		}

		defer resp.Body.Close()

		status <- resp.StatusCode
	}()

	<-submitting

	err := srv.Shutdown(t.Context())
	if err != nil {
		t.Error(err)
	}

	err = <-runErr
	if err != nil {
		t.Errorf("unexpected error after a clean shutdown: %v", err)
	}

	if got := <-status; got != http.StatusResetContent {
		t.Errorf("unexpected status %d for a request during the shutdown", got)
	}
}
