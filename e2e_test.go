// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anttikivi/ratatoskr/internal/config"
	"github.com/anttikivi/ratatoskr/internal/server"
	"github.com/anttikivi/ratatoskr/internal/smtptest"
)

const (
	contactPayload = `{"name":"Väinö Mäkinen","email":"vaino@example.org","phone":"",` +
		`"message":"Hei!\nÄäkköset & <b>","consent":true,"website":""}`
	rentalPayload = `{"name":"Väinö Mäkinen","email":"vaino@example.org","message":"Hei!","consent":true,` +
		`"rentalItems":[{"count":12,"name":"Tuoli"},{"count":3,"name":"Pöytä"}]}`

	e2eMembers = `
        "name": {"type": "string", "required": true},
        "email": {"type": "string", "required": true},
        "phone": {"type": "string"},
        "message": {"type": "string", "required": true},
        "consent": {"type": "bool", "required": true},
        "website": {"type": "string", "honeypot": true}`
	e2eEndpoint = `
      "token": "test-token",
      "allowedOrigins": ["https://example.com"],
      "from": "Verkkosivut Ääkkönen <sender@example.com>",
      "to": ["one@example.com", "two@example.com"],
      "replyToMember": "email",
      "subjectTemplate": "Uusi yhteydenottopyyntö: {{.name}}",
      "textTemplate": "message.txt",
      "htmlTemplate": "message.html"`
	rentalMember = `"rentalItems": {"type": "objects", "members": {
          "count": {"type": "int", "required": true},
          "name": {"type": "string", "required": true}
        }}`
)

// syncBuffer is a buffer for logs that can be used concurrently.
type syncBuffer struct {
	buffer bytes.Buffer
	mu     sync.Mutex
}

// program is a running server that sends its emails to a fake SMTP server.
type program struct {
	server *server.Server
	logs   *syncBuffer
	// disconnected receives a value when the context of a request is canceled.
	disconnected chan struct{}
	url          string
}

func (b *syncBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buffer.Write(data) //nolint:wrapcheck // never fails
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buffer.String()
}

// startProgram starts the server with the endpoints "contact" and "rental" in
// the same way as the program itself. The server is shut down when the test
// finishes.
func startProgram(t *testing.T, smtpServer *smtptest.Server, timeout time.Duration) *program {
	t.Helper()

	smtpServer.Start(t)

	dir := t.TempDir()
	files := map[string]string{
		"message.txt":         "{{.name}}, {{.email}}{{if .phone}}, {{.phone}}{{end}}\n\n{{.message}}\n",
		"message.html":        "<h1>{{.name}}</h1>\n<p>{{.message}}</p>\n",
		"rental/message.txt":  "{{range .rentalItems}}{{.count}} kpl {{.name}}\n{{end}}",
		"rental/message.html": "{{with .rentalItems}}<ol>{{range .}}<li>{{.count}} {{.name}}</li>{{end}}</ol>{{end}}\n",
		configName: fmt.Sprintf(`{
  "httpAddress": "127.0.0.1:1",
  "bodyMaxBytes": 1024,
  "rateLimit": {"perIpPerEndpoint": 100, "window": "1m"},
  "smtp": {"host": "127.0.0.1", "port": %d, "tlsMode": "none", "timeout": %q},
  "endpoints": {
    "contact": {%s, "members": {%s}},
    "rental": {%s, "members": {%s, %s}}
  }
}`, smtpServer.Port(), timeout, e2eEndpoint, e2eMembers,
			strings.ReplaceAll(e2eEndpoint, `"message.`, `"rental/message.`), e2eMembers, rentalMember),
	}

	err := os.Mkdir(filepath.Join(dir, "rental"), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	for name, content := range files {
		err = os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	cfg, err := config.Load(filepath.Join(dir, configName), config.Overrides{LogLevel: nil, HTTPAddress: ""})
	if err != nil {
		t.Fatal(err)
	}

	logs := new(syncBuffer)

	srv, err := newServer(cfg, slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}

	disconnected := make(chan struct{}, 1)
	handler := srv.HTTPServer.Handler
	srv.HTTPServer.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stop := context.AfterFunc(r.Context(), func() { disconnected <- struct{}{} })
		defer stop()

		handler.ServeHTTP(w, r)
	})

	// The config does not allow port 0, so use a separate listener.
	listener := listen(t)
	done := make(chan struct{})

	go func() {
		defer close(done)

		_ = srv.HTTPServer.Serve(listener)
	}()

	t.Cleanup(func() {
		_ = srv.HTTPServer.Close()

		<-done
	})

	return &program{server: srv, logs: logs, disconnected: disconnected, url: "http://" + listener.Addr().String()}
}

// post sends a submission and returns the status.
func (p *program) post(ctx context.Context, endpoint, body string) (int, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url+"/v1/submit/"+endpoint, strings.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("failed to create the request: %w", err)
	}

	r.Header.Set("Origin", "https://example.com")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Ratatoskr-Token", "test-token")

	response, err := http.DefaultClient.Do(r)
	if err != nil {
		return 0, fmt.Errorf("failed to send the request: %w", err)
	}

	defer response.Body.Close()

	return response.StatusCode, nil
}

// expectStatus sends a submission and checks the status and that the logs do
// not contain submitted values or the token.
func (p *program) expectStatus(t *testing.T, endpoint, body string, want int) {
	t.Helper()

	status, err := p.post(t.Context(), endpoint, body)
	if err != nil {
		t.Fatal(err)
	}

	if status != want {
		t.Errorf("expected status %d, got %d", want, status)
	}

	p.expectCleanLogs(t)
}

func (p *program) expectCleanLogs(t *testing.T) {
	t.Helper()

	logs := p.logs.String()
	for _, value := range []string{"Väinö", "V\\u00e4in\\u00f6", "vaino", "Hei", "Tuoli", "test-token"} {
		if strings.Contains(logs, value) {
			t.Errorf("the logs contain %q: %s", value, logs)
		}
	}
}

func TestSubmissionIsSent(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		body string
		text string
		html string
	}{
		"contact": {
			body: contactPayload,
			text: "Väinö Mäkinen, vaino@example.org\n\nHei!\nÄäkköset & <b>\n",
			html: "<h1>Väinö Mäkinen</h1>\n<p>Hei!\nÄäkköset &amp; &lt;b&gt;</p>\n",
		},
		"rental": {
			body: rentalPayload,
			text: "12 kpl Tuoli\n3 kpl Pöytä\n",
			html: "<ol><li>12 Tuoli</li><li>3 Pöytä</li></ol>\n",
		},
	}

	for endpoint, test := range tests {
		t.Run(endpoint, func(t *testing.T) {
			t.Parallel()

			smtpServer := smtptest.New(t, "none")
			p := startProgram(t, smtpServer, 10*time.Second)

			p.expectStatus(t, endpoint, test.body, http.StatusResetContent)

			if !strings.Contains(p.logs.String(), "submission sent") {
				t.Errorf("the submission is not in the logs: %s", p.logs)
			}

			messages := smtpServer.Messages()
			if len(messages) != 1 {
				t.Fatalf("expected 1 message, got %d", len(messages))
			}

			got := messages[0]
			if got.From != "sender@example.com" ||
				!slices.Equal(got.To, []string{"one@example.com", "two@example.com"}) {
				t.Errorf("unexpected envelope: from %q to %q", got.From, got.To)
			}

			from, err := got.Header.AddressList("From")
			if err != nil || len(from) != 1 || from[0].Name != "Verkkosivut Ääkkönen" {
				t.Errorf("unexpected From header %v: %v", from, err)
			}

			replyTo, err := got.Header.AddressList("Reply-To")
			if err != nil || len(replyTo) != 1 || replyTo[0].Address != "vaino@example.org" {
				t.Errorf("unexpected Reply-To header %v: %v", replyTo, err)
			}

			if got.Subject != "Uusi yhteydenottopyyntö: Väinö Mäkinen" {
				t.Errorf("unexpected subject %q", got.Subject)
			}

			if got.Text != test.text || got.HTML != test.html {
				t.Errorf("unexpected bodies: %q and %q", got.Text, got.HTML)
			}
		})
	}
}

func TestSubmissionIsNotSent(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		body string
		log  string
		want int
	}{
		"honeypot": {
			strings.Replace(contactPayload, `"website":""`, `"website":"Hei"`, 1),
			"discarded because of the honeypot",
			http.StatusResetContent,
		},
		"no consent": {
			strings.Replace(contactPayload, "true", "false", 1), `member \"consent\"`, http.StatusBadRequest,
		},
		"invalid Reply-To": {
			strings.Replace(contactPayload, "@", " ", 1), `member \"email\"`, http.StatusBadRequest,
		},
		"header injection": {
			strings.Replace(contactPayload, "Mäkinen", `\r\nBcc: a@example.com`, 1), "subject", http.StatusBadRequest,
		},
		"malformed": {contactPayload[1:], "expected a JSON object", http.StatusBadRequest},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			smtpServer := smtptest.New(t, "none")
			p := startProgram(t, smtpServer, 10*time.Second)

			p.expectStatus(t, "contact", test.body, test.want)

			if len(smtpServer.Commands()) != 0 {
				t.Error("connected to the SMTP server")
			}

			if !strings.Contains(p.logs.String(), test.log) {
				t.Errorf("expected %q in the logs: %s", test.log, p.logs)
			}
		})
	}
}

func TestSubmissionDeliveryFails(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		reply func(t *testing.T, step string) string
		log   string
	}{
		"rejected recipient": {func(_ *testing.T, step string) string {
			if strings.HasPrefix(step, "RCPT") {
				return "550 unknown user vaino"
			}

			return ""
		}, "RCPT TO for <one@example.com>: the server replied with 550"},
		"rejected message": {func(_ *testing.T, step string) string {
			if step == smtptest.StepMessage {
				return "554 spam: Väinö Mäkinen"
			}

			return ""
		}, "the server replied with 554"},
		"timeout": {func(t *testing.T, step string) string {
			t.Helper()

			if step == smtptest.StepMessage {
				<-t.Context().Done()

				return smtptest.Disconnect
			}

			return ""
		}, "timed out"},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			smtpServer := smtptest.New(t, "none")
			smtpServer.Reply = func(step string) string { return test.reply(t, step) }
			p := startProgram(t, smtpServer, time.Second)

			p.expectStatus(t, "contact", contactPayload, http.StatusBadGateway)

			if len(smtpServer.Messages()) != 0 {
				t.Error("the message was accepted")
			}

			if !strings.Contains(p.logs.String(), test.log) {
				t.Errorf("expected %q in the logs: %s", test.log, p.logs)
			}
		})
	}
}

// The email must be sent even if the client disconnects, and shutting down must
// wait for it.
func TestSubmissionIsSentAfterClientDisconnects(t *testing.T) {
	t.Parallel()

	receiving := make(chan struct{})
	release := make(chan struct{})

	smtpServer := smtptest.New(t, "none")
	smtpServer.Reply = func(step string) string {
		if step == smtptest.StepMessage {
			close(receiving)
			<-release
		}

		return ""
	}

	prog := startProgram(t, smtpServer, 30*time.Second)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	posted := make(chan error, 1)

	go func() {
		_, err := prog.post(ctx, "contact", contactPayload)
		posted <- err
	}()

	<-receiving
	cancel()

	err := <-posted
	if err == nil {
		t.Error("the client did not disconnect")
	}

	<-prog.disconnected

	shutdown := make(chan error, 1)

	go func() {
		defer close(shutdown)

		shutdown <- prog.server.Shutdown(t.Context())
	}()

	select {
	case err = <-shutdown:
		t.Errorf("the shutdown did not wait for the email: %v", err)
	case <-time.After(300 * time.Millisecond):
	}

	close(release)

	err = <-shutdown
	if err != nil {
		t.Error(err)
	}

	if n := len(smtpServer.Messages()); n != 1 {
		t.Errorf("expected 1 message, got %d", n)
	}

	if !strings.Contains(prog.logs.String(), "status=205") {
		t.Errorf("the submission did not succeed: %s", prog.logs)
	}

	prog.expectCleanLogs(t)
}
