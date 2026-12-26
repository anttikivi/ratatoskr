// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anttikivi/ratatoskr/internal/config"
	"github.com/anttikivi/ratatoskr/internal/smtptest"
)

const (
	exampleContactName = "contact"
	exampleRentalName  = "rental"

	exampleSubjectEN = "New contact request: Maija Meikäläinen"
	exampleSubjectFI = "Uusi yhteydenottopyyntö: Maija Meikäläinen"

	exampleContact = `{"name":"Maija Meikäläinen","email":"maija@example.org","phone":"+358 40 123 4567",` +
		`"message":"Hei!\n\nOnko <teltta> & \"tuolit\" vapaana?","consent":true,"website":""}`
	exampleRental = `{"name":"Maija Meikäläinen","email":"maija@example.org","message":"Hei!","consent":true,` +
		`"rentalItems":[{"count":12,"name":"Tuoli"},{"count":3,"name":"Pöytä"}]}`
	exampleRentalWithoutItems = `{"name":"Maija Meikäläinen","email":"maija@example.org","phone":"",` +
		`"message":"Hei!","consent":true,"website":"","rentalItems":[]}`
)

// exampleTest is a submission to one of the example endpoints with the expected
// results for one language.
type exampleTest struct {
	endpoint string
	body     string
	subject  string
	text     string
	// html contains the lines between the introduction and the end of the body.
	html string
}

// loadExample loads the example config with the templates of the given
// language. The emails are sent to smtpServer instead of the server in the
// config.
func loadExample(t *testing.T, language string, smtpServer *smtptest.Server) *config.Config {
	t.Helper()
	t.Setenv("SMTP_PASSWORD", smtptest.Password)

	cfg, err := config.Load(filepath.Join("examples", configName), config.Overrides{LogLevel: nil, HTTPAddress: ""})
	if err != nil {
		t.Fatal(err)
	}

	if cfg.SMTP.Password != smtptest.Password {
		t.Error("the SMTP password was not read from the environment")
	}

	cfg.SMTP.Host = "127.0.0.1"
	cfg.SMTP.Port = smtpServer.Port()
	cfg.SMTP.TLSMode = "none"
	cfg.SMTP.Username = ""
	cfg.SMTP.Password = ""

	if language == "en" {
		return cfg
	}

	for name := range cfg.Endpoints {
		endpoint := cfg.Endpoints[name]
		endpoint.SubjectTemplate = "Uusi yhteydenottopyyntö: {{.name}}"
		endpoint.TextTemplate = filepath.Join("examples", "templates", language, name+".txt")
		endpoint.HTMLTemplate = filepath.Join("examples", "templates", language, name+".html")
		cfg.Endpoints[name] = endpoint
	}

	return cfg
}

// submitExample sends the submission through the server like a website behind
// the example reverse proxy would and returns the resulting email.
func submitExample(
	t *testing.T,
	handler http.Handler,
	endpoint *config.Endpoint,
	smtpServer *smtptest.Server,
	test *exampleTest,
) *smtptest.Message {
	t.Helper()

	r := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/submit/"+test.endpoint,
		strings.NewReader(test.body),
	)
	r.RemoteAddr = "127.0.0.1:50000"
	r.Header.Set("X-Real-IP", "192.0.2.1")
	r.Header.Set("Origin", endpoint.AllowedOrigins[0])
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Ratatoskr-Token", endpoint.Token)

	sent := len(smtpServer.Messages())
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, r)

	if response.Code != http.StatusResetContent {
		t.Fatalf("expected status %d, got %d", http.StatusResetContent, response.Code)
	}

	messages := smtpServer.Messages()
	if len(messages) != sent+1 {
		t.Fatalf("expected 1 new message, got %d", len(messages)-sent)
	}

	return messages[sent]
}

func (e *exampleTest) check(t *testing.T, language string, endpoint *config.Endpoint, got *smtptest.Message) {
	t.Helper()

	if !slices.Equal(got.To, endpoint.To) {
		t.Errorf("unexpected recipients %q", got.To)
	}

	replyTo := got.Header.Get("Reply-To")
	if replyTo != "<maija@example.org>" {
		t.Errorf("unexpected Reply-To header %q", replyTo)
	}

	if got.Subject != e.subject {
		t.Errorf("expected subject %q, got %q", e.subject, got.Subject)
	}

	if got.Text != e.text {
		t.Errorf("expected text:\n%s\ngot:\n%s", e.text, got.Text)
	}

	// The whole documents would only repeat the templates.
	start := "<!doctype html>\n<html lang=\"" + language + "\">\n  <head>\n    <meta charset=\"utf-8\">\n"
	if !strings.HasPrefix(got.HTML, start) {
		t.Errorf("expected the HTML to start with:\n%s\ngot:\n%s", start, got.HTML)
	}

	intro, _, _ := strings.Cut(e.text, "\n")

	_, content, ok := strings.Cut(got.HTML, "<p>"+intro+"</p>\n")
	if !ok {
		t.Errorf("no introduction in the HTML:\n%s", got.HTML)
	}

	want := e.html + "  </body>\n</html>\n"
	if content != want {
		t.Errorf("expected HTML content:\n%s\ngot:\n%s", want, content)
	}

	for _, unwanted := range []string{"SPDX", "://", "<script", "<img", "<link"} {
		if strings.Contains(got.HTML, unwanted) {
			t.Errorf("the HTML contains %q:\n%s", unwanted, got.HTML)
		}
	}
}

//nolint:paralleltest // needs an environment variable
func TestExamples(t *testing.T) {
	const pre = `<pre style="margin: 0; font-family: Arial, Helvetica, sans-serif; font-size: 16px; ` +
		`white-space: pre-wrap;">`

	tests := map[string][]exampleTest{
		"en": {
			{
				endpoint: exampleContactName,
				body:     exampleContact,
				subject:  exampleSubjectEN,
				text: `A new contact request was sent from the website.

Name: Maija Meikäläinen
Email: maija@example.org
Phone: +358 40 123 4567

Message:
Hei!

Onko <teltta> & "tuolit" vapaana?
`,
				html: `    <p><strong>Name:</strong> Maija Meikäläinen</p>
    <p><strong>Email:</strong> maija@example.org</p>
    <p><strong>Phone:</strong> &#43;358 40 123 4567</p>
    <p><strong>Message:</strong></p>
    ` + pre + `Hei!

Onko &lt;teltta&gt; &amp; &#34;tuolit&#34; vapaana?</pre>
`,
			},
			{
				endpoint: exampleRentalName,
				body:     exampleRental,
				subject:  exampleSubjectEN,
				text: `A new contact request was sent from the website.

Name: Maija Meikäläinen
Email: maija@example.org

Message:
Hei!

Rental items:
12 x Tuoli
3 x Pöytä
`,
				html: `    <p><strong>Name:</strong> Maija Meikäläinen</p>
    <p><strong>Email:</strong> maija@example.org</p>
    <p><strong>Message:</strong></p>
    ` + pre + `Hei!</pre>
    <p><strong>Rental items:</strong></p>
    <ul>
      <li>12 x Tuoli</li>
      <li>3 x Pöytä</li>
    </ul>
`,
			},
			{
				endpoint: exampleRentalName,
				body:     exampleRentalWithoutItems,
				subject:  exampleSubjectEN,
				text: `A new contact request was sent from the website.

Name: Maija Meikäläinen
Email: maija@example.org

Message:
Hei!
`,
				html: `    <p><strong>Name:</strong> Maija Meikäläinen</p>
    <p><strong>Email:</strong> maija@example.org</p>
    <p><strong>Message:</strong></p>
    ` + pre + `Hei!</pre>
`,
			},
		},
		"fi": {
			{
				endpoint: exampleContactName,
				body:     exampleContact,
				subject:  exampleSubjectFI,
				text: `Verkkosivustolta lähetettiin uusi yhteydenottopyyntö.

Nimi: Maija Meikäläinen
Sähköposti: maija@example.org
Puhelinnumero: +358 40 123 4567

Viesti:
Hei!

Onko <teltta> & "tuolit" vapaana?
`,
				html: `    <p><strong>Nimi:</strong> Maija Meikäläinen</p>
    <p><strong>Sähköposti:</strong> maija@example.org</p>
    <p><strong>Puhelinnumero:</strong> &#43;358 40 123 4567</p>
    <p><strong>Viesti:</strong></p>
    ` + pre + `Hei!

Onko &lt;teltta&gt; &amp; &#34;tuolit&#34; vapaana?</pre>
`,
			},
			{
				endpoint: exampleRentalName,
				body:     exampleRental,
				subject:  exampleSubjectFI,
				text: `Verkkosivustolta lähetettiin uusi yhteydenottopyyntö.

Nimi: Maija Meikäläinen
Sähköposti: maija@example.org

Viesti:
Hei!

Vuokrattavat tuotteet:
12 kpl Tuoli
3 kpl Pöytä
`,
				html: `    <p><strong>Nimi:</strong> Maija Meikäläinen</p>
    <p><strong>Sähköposti:</strong> maija@example.org</p>
    <p><strong>Viesti:</strong></p>
    ` + pre + `Hei!</pre>
    <p><strong>Vuokrattavat tuotteet:</strong></p>
    <ul>
      <li>12 kpl Tuoli</li>
      <li>3 kpl Pöytä</li>
    </ul>
`,
			},
			{
				endpoint: exampleRentalName,
				body:     exampleRentalWithoutItems,
				subject:  exampleSubjectFI,
				text: `Verkkosivustolta lähetettiin uusi yhteydenottopyyntö.

Nimi: Maija Meikäläinen
Sähköposti: maija@example.org

Viesti:
Hei!
`,
				html: `    <p><strong>Nimi:</strong> Maija Meikäläinen</p>
    <p><strong>Sähköposti:</strong> maija@example.org</p>
    <p><strong>Viesti:</strong></p>
    ` + pre + `Hei!</pre>
`,
			},
		},
	}

	for language, languageTests := range tests {
		t.Run(language, func(t *testing.T) {
			smtpServer := smtptest.New(t, "none")
			smtpServer.Start(t)

			cfg := loadExample(t, language, smtpServer)

			// This also renders the templates with samples.
			srv, err := newServer(cfg, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}

			// The example files for systemd and nginx, and their comments, rely
			// on this.
			if srv.ShutdownTimeout() != 25*time.Second {
				t.Errorf("unexpected shutdown timeout %s", srv.ShutdownTimeout())
			}

			for i := range languageTests {
				test := &languageTests[i]
				endpoint := cfg.Endpoints[test.endpoint]
				message := submitExample(t, srv.HTTPServer.Handler, &endpoint, smtpServer, test)
				test.check(t, language, &endpoint, message)
			}
		})
	}
}

func TestExampleConfigPassesCheck(t *testing.T) {
	t.Parallel()

	cmd := newCommand(t, commandCheck, "-config", filepath.Join("examples", configName))
	cmd.Env = append(cmd.Env, "SMTP_PASSWORD="+testPassword)

	checkCommand(t, cmd, "")
}
