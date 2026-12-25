// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package mailer //nolint:testpackage // trust the certificate of the fake server

import (
	"context"
	"crypto/tls"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anttikivi/ratatoskr/internal/config"
	"github.com/anttikivi/ratatoskr/internal/smtptest"
)

const (
	modeSTARTTLS = "starttls"
	modeImplicit = "implicit"
	modeNone     = "none"

	authPlain = "PLAIN"
	stepRcpt  = "RCPT"
)

func testMessage() *Message {
	return &Message{
		From:    "Lähettäjä <sender@example.com>",
		To:      []string{"one@example.com", "Two <two@example.com>"},
		ReplyTo: "visitor@example.org",
		Subject: "Uusi yhteydenottopyyntö: Väinö",
		Text:    "Hyvää päivää!\n.\nToinen rivi",
		HTML:    "<p>Hyvää päivää!</p>",
	}
}

// newTestMailer starts the server and returns a mailer for it. If the server
// requires authentication, the mailer has the right credentials.
func newTestMailer(t *testing.T, server *smtptest.Server, mode string) *Mailer {
	t.Helper()

	server.Start(t)

	cfg := &config.SMTP{ //nolint:exhaustruct_v5 // use defaults
		Host:    "127.0.0.1",
		Port:    server.Port(),
		TLSMode: mode,
		Timeout: config.Duration(30 * time.Second),
	}

	if server.Auth != "" {
		cfg.Username = smtptest.Username
		cfg.Password = smtptest.Password
	}

	m, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	m.tlsConfig.RootCAs = server.Roots

	return m
}

// expectDeliveryError checks that sending failed at the given stage and that
// neither the message nor the credentials are in the error.
func expectDeliveryError(t *testing.T, err error, failed stage, code int, detail string) {
	t.Helper()

	deliveryErr, ok := errors.AsType[*DeliveryError](err)
	if !ok {
		t.Fatalf("expected a delivery error, got: %v", err)
	}

	if deliveryErr.stage != failed || deliveryErr.Code() != code || !strings.Contains(err.Error(), detail) {
		t.Errorf("expected %q with code %d and %q, got: %v", failed, code, detail, err)
	}

	for _, secret := range []string{
		"visitor", "Uusi", "Väinö", "päivää", smtptest.Username, smtptest.Password,
	} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("the error contains %q: %v", secret, err)
		}
	}
}

// replyTo returns a Server.Reply function that overrides the replies to the
// commands with the given prefix.
func replyTo(prefix, reply string) func(step string) string {
	return func(step string) string {
		if strings.HasPrefix(step, prefix) {
			return reply
		}

		return ""
	}
}

// stallAt returns a Server.Reply function that does not reply to the commands
// with the given prefix until the test ends.
func stallAt(t *testing.T, prefix string) func(step string) string {
	t.Helper()

	return func(step string) string {
		if strings.HasPrefix(step, prefix) {
			<-t.Context().Done()

			return smtptest.Disconnect
		}

		return ""
	}
}

func TestSend(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		mode string
		auth string
	}{
		"none":              {mode: modeNone, auth: ""},
		"starttls":          {mode: modeSTARTTLS, auth: ""},
		"starttls, PLAIN":   {mode: modeSTARTTLS, auth: "LOGIN PLAIN"},
		"starttls, LOGIN":   {mode: modeSTARTTLS, auth: "CRAM-MD5 LOGIN"},
		"implicit, no auth": {mode: modeImplicit, auth: ""},
		"implicit, PLAIN":   {mode: modeImplicit, auth: authPlain},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			server := smtptest.New(t, test.mode)
			server.Auth = test.auth

			message := testMessage()

			err := newTestMailer(t, server, test.mode).Send(t.Context(), message)
			if err != nil {
				t.Fatal(err)
			}

			messages := server.Messages()
			if len(messages) != 1 {
				t.Fatalf("expected 1 message, got %d", len(messages))
			}

			got := messages[0]
			if got.From != "sender@example.com" ||
				!slices.Equal(got.To, []string{"one@example.com", "two@example.com"}) {
				t.Errorf("unexpected envelope: from %q to %q", got.From, got.To)
			}

			if got.Subject != message.Subject || got.Text != message.Text || got.HTML != message.HTML {
				t.Errorf("unexpected content: %+v", got)
			}

			if replyTo := got.Header.Get("Reply-To"); replyTo != "<visitor@example.org>" {
				t.Errorf("unexpected Reply-To %q", replyTo)
			}

			if id := got.Header.Get("Message-Id"); !strings.HasSuffix(id, "@example.com>") {
				t.Errorf("unexpected Message-ID %q", id)
			}

			if strings.ContainsFunc(got.Raw, func(r rune) bool { return r > '~' }) {
				t.Errorf("the message contains unencoded characters: %q", got.Raw)
			}

			if slices.ContainsFunc(server.Commands(), func(command string) bool {
				return strings.Contains(command, "SMTPUTF8")
			}) {
				t.Error("asked for SMTPUTF8 without needing it")
			}
		})
	}
}

func TestSendHeloName(t *testing.T) {
	t.Parallel()

	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}

	for name, test := range map[string]struct{ heloName, want string }{
		"configured": {"forms.example.com", "EHLO forms.example.com"},
		"default":    {"", "EHLO " + hostname},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			server := smtptest.New(t, modeSTARTTLS)
			server.Start(t)

			m, err := New(&config.SMTP{ //nolint:exhaustruct_v5 // use defaults
				Host:     "127.0.0.1",
				HeloName: test.heloName,
				Port:     server.Port(),
				TLSMode:  modeSTARTTLS,
				Timeout:  config.Duration(30 * time.Second),
			})
			if err != nil {
				t.Fatal(err)
			}

			m.tlsConfig.RootCAs = server.Roots

			err = m.Send(t.Context(), testMessage())
			if err != nil {
				t.Fatal(err)
			}

			var got []string

			for _, command := range server.Commands() {
				if strings.HasPrefix(command, "EHLO") {
					got = append(got, command)
				}
			}

			// The client introduces itself again after STARTTLS.
			if want := []string{test.want, test.want}; !slices.Equal(got, want) {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

func TestSendSingleBody(t *testing.T) {
	t.Parallel()

	for _, message := range []*Message{
		{From: "a@example.com", To: []string{"b@example.com"}, ReplyTo: "", Subject: "", Text: "text", HTML: ""},
		{From: "a@example.com", To: []string{"b@example.com"}, ReplyTo: "", Subject: "", Text: "", HTML: "<p>a</p>"},
	} {
		server := smtptest.New(t, modeNone)

		err := newTestMailer(t, server, modeNone).Send(t.Context(), message)
		if err != nil {
			t.Fatal(err)
		}

		// The message always ends with a newline.
		got := server.Messages()[0]
		if strings.TrimSpace(got.Text) != message.Text || strings.TrimSpace(got.HTML) != message.HTML {
			t.Errorf("unexpected bodies: %q and %q", got.Text, got.HTML)
		}

		if _, ok := got.Header["Reply-To"]; ok {
			t.Error("unexpected Reply-To header")
		}
	}
}

func TestSendRejected(t *testing.T) {
	t.Parallel()

	// The server repeats confidential values to check that they are not in the
	// errors.
	const text = " visitor " + smtptest.Username + " päivää"

	tests := map[string]struct {
		step   string
		reply  string
		detail string
		failed stage
		code   int
	}{
		"greeting":       {smtptest.StepGreeting, "554" + text, "554", stageGreeting, 554},
		"hello":          {"EHLO", "421" + text, "421", stageHello, 421},
		"sender":         {"MAIL", "550" + text, "550", stageMail, 550},
		"recipient":      {"RCPT TO:<two@", "550" + text, "for <two@example.com>", stageRcpt, 550},
		"data":           {"DATA", "451" + text, "451", stageData, 451},
		"message":        {smtptest.StepMessage, "554" + text, "554", stageReply, 554},
		"lost reply":     {smtptest.StepMessage, smtptest.Disconnect, "may still have accepted", stageReply, 0},
		"malformed":      {smtptest.StepMessage, "x" + text, "unexpected error", stageReply, 0},
		"malformed MAIL": {"MAIL", "x" + text, "unexpected error", stageMail, 0},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			server := smtptest.New(t, modeNone)
			server.Reply = func(step string) string {
				// The client tries HELO after EHLO has failed.
				if test.step == "EHLO" && strings.HasPrefix(step, "HELO") {
					return test.reply
				}

				return replyTo(test.step, test.reply)(step)
			}

			err := newTestMailer(t, server, modeNone).Send(t.Context(), testMessage())
			expectDeliveryError(t, err, test.failed, test.code, test.detail)

			if n := len(server.Messages()); n != 0 {
				t.Errorf("the server accepted %d messages", n)
			}
		})
	}
}

func TestSendDoesNotRetry(t *testing.T) {
	t.Parallel()

	server := smtptest.New(t, modeNone)
	server.Reply = replyTo(smtptest.StepMessage, "451 try again")

	err := newTestMailer(t, server, modeNone).Send(t.Context(), testMessage())
	expectDeliveryError(t, err, stageReply, 451, "")

	count := 0

	for _, command := range server.Commands() {
		if command == "DATA" {
			count++
		}
	}

	if count != 1 {
		t.Errorf("sent the message %d times", count)
	}
}

func TestSendSucceedsIfQuitFails(t *testing.T) {
	t.Parallel()

	for _, reply := range []string{smtptest.Disconnect, "500 error"} {
		server := smtptest.New(t, modeNone)
		server.Reply = replyTo("QUIT", reply)

		err := newTestMailer(t, server, modeNone).Send(t.Context(), testMessage())
		if err != nil {
			t.Errorf("reply %q: %v", reply, err)
		}
	}
}

func TestSendRequiresSTARTTLS(t *testing.T) {
	t.Parallel()

	server := smtptest.New(t, modeNone)

	m := newTestMailer(t, server, modeSTARTTLS)
	m.cfg.Username, m.cfg.Password = smtptest.Username, smtptest.Password

	err := m.Send(t.Context(), testMessage())
	expectDeliveryError(t, err, stageSTARTTLS, 0, errNoSTARTTLS.Error())

	for _, command := range server.Commands() {
		if !strings.HasPrefix(command, "EHLO") {
			t.Errorf("sent %q without encryption", command)
		}
	}
}

func TestSendRejectsInsecureTLS(t *testing.T) {
	t.Parallel()

	for mode, failed := range map[string]stage{modeSTARTTLS: stageSTARTTLS, modeImplicit: stageTLS} {
		t.Run(mode+", untrusted certificate", func(t *testing.T) {
			t.Parallel()

			m := newTestMailer(t, smtptest.New(t, mode), mode)
			m.tlsConfig.RootCAs = nil

			err := m.Send(t.Context(), testMessage())
			expectDeliveryError(t, err, failed, 0, "certificate")
		})

		t.Run(mode+", TLS 1.1", func(t *testing.T) {
			t.Parallel()

			server := smtptest.New(t, mode)
			server.TLSConfig.MinVersion = tls.VersionTLS10
			server.TLSConfig.MaxVersion = tls.VersionTLS11

			err := newTestMailer(t, server, mode).Send(t.Context(), testMessage())
			expectDeliveryError(t, err, failed, 0, "protocol version")
		})
	}
}

func TestSendAuthenticationFailure(t *testing.T) {
	t.Parallel()

	for _, mechanism := range []string{authPlain, "LOGIN"} {
		server := smtptest.New(t, modeSTARTTLS)
		server.Auth = mechanism

		m := newTestMailer(t, server, modeSTARTTLS)
		m.cfg.Password = "wrong-password"

		// The fake server repeats the credentials in its reply.
		err := m.Send(t.Context(), testMessage())
		expectDeliveryError(t, err, stageAuth, 535, "535")

		if strings.Contains(err.Error(), "wrong-password") {
			t.Errorf("the error contains the password: %v", err)
		}
	}

	server := smtptest.New(t, modeSTARTTLS)
	server.Auth = "CRAM-MD5"

	err := newTestMailer(t, server, modeSTARTTLS).Send(t.Context(), testMessage())
	expectDeliveryError(t, err, stageAuth, 0, errAuthMechanism.Error())
}

func TestSendConnectionRefused(t *testing.T) {
	t.Parallel()

	m := newTestMailer(t, smtptest.New(t, modeNone), modeNone)
	m.cfg.Port = 1

	err := m.Send(t.Context(), testMessage())
	expectDeliveryError(t, err, stageConnect, 0, "refused")
}

func TestSendTimeout(t *testing.T) {
	t.Parallel()

	const timeout = 300 * time.Millisecond

	tests := map[string]struct {
		mode   string
		step   string
		failed stage
	}{
		"greeting":               {modeNone, smtptest.StepGreeting, stageGreeting},
		"greeting without TLS":   {modeImplicit, "", stageTLS},
		"handshake":              {modeSTARTTLS, "STARTTLS", stageSTARTTLS},
		"recipient":              {modeNone, stepRcpt, stageRcpt},
		"recipient, STARTTLS":    {modeSTARTTLS, stepRcpt, stageRcpt},
		"recipient, implicit":    {modeImplicit, stepRcpt, stageRcpt},
		"final reply":            {modeNone, smtptest.StepMessage, stageReply},
		"final reply, encrypted": {modeImplicit, smtptest.StepMessage, stageReply},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			serverMode := test.mode
			if test.failed == stageTLS {
				// The server waits for a command and the client for the
				// handshake.
				serverMode = modeNone
			}

			server := smtptest.New(t, serverMode)
			server.Reply = stallAt(t, test.step)

			m := newTestMailer(t, server, test.mode)
			m.cfg.Timeout = config.Duration(timeout)

			start := time.Now()
			err := m.Send(t.Context(), testMessage())
			duration := time.Since(start)

			expectDeliveryError(t, err, test.failed, 0, "timed out")

			if duration < timeout || duration > timeout+2*time.Second {
				t.Errorf("timed out in %s", duration)
			}
		})
	}
}

// The timeout must cover the whole exchange instead of each command.
func TestSendTimeoutCoversWholeExchange(t *testing.T) {
	t.Parallel()

	const timeout = time.Second

	server := smtptest.New(t, modeNone)
	server.Reply = func(string) string {
		time.Sleep(timeout / 3)

		return ""
	}

	m := newTestMailer(t, server, modeNone)
	m.cfg.Timeout = config.Duration(timeout)

	start := time.Now()
	err := m.Send(t.Context(), testMessage())

	expectDeliveryError(t, err, stageMail, 0, "timed out")

	if duration := time.Since(start); duration > 2*timeout {
		t.Errorf("timed out in %s", duration)
	}
}

func TestSendCanceled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	server := smtptest.New(t, modeNone)
	server.Reply = func(step string) string {
		if step == smtptest.StepMessage {
			cancel()
			<-t.Context().Done()

			return smtptest.Disconnect
		}

		return ""
	}

	err := newTestMailer(t, server, modeNone).Send(ctx, testMessage())
	expectDeliveryError(t, err, stageReply, 0, "canceled")
}

func TestSendConcurrently(t *testing.T) {
	t.Parallel()

	const count = 10

	server := smtptest.New(t, modeSTARTTLS)
	server.Auth = authPlain
	m := newTestMailer(t, server, modeSTARTTLS)

	var wg sync.WaitGroup

	for range count {
		wg.Go(func() {
			err := m.Send(t.Context(), testMessage())
			if err != nil {
				t.Error(err)
			}
		})
	}

	wg.Wait()

	if n := len(server.Messages()); n != count {
		t.Errorf("expected %d messages, got %d", count, n)
	}
}

func TestComposeSubject(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("x", 100)

	tests := map[string]struct {
		subject string
		want    string
	}{
		"newlines":      {"a\r\nBcc: victim@example.com\n\nbody", "a Bcc: victim@example.com body"},
		"spaces":        {long + "  " + long + strings.Repeat(" ", 200) + "a ", long + " " + long + " a"},
		"long, encoded": {strings.Repeat("ä", 300), strings.Repeat("ä", 300)},
		"control":       {"a\x00b", "a\x00b"},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			message := testMessage()
			message.Subject = test.subject

			server := smtptest.New(t, modeNone)

			err := newTestMailer(t, server, modeNone).Send(t.Context(), message)
			if err != nil {
				t.Fatal(err)
			}

			got := server.Messages()[0]
			if got.Subject != test.want {
				t.Errorf("expected %q, got %q", test.want, got.Subject)
			}

			if _, ok := got.Header["Bcc"]; ok {
				t.Error("the subject added a header")
			}

			header, _, _ := strings.Cut(got.Raw, "\n\n")
			for line := range strings.Lines(header) {
				if strings.TrimSpace(line) == "" {
					t.Errorf("the header has a blank line: %q", header)
				}
			}
		})
	}
}

func TestComposeRejectsInvalidAddresses(t *testing.T) {
	t.Parallel()

	const address = "visitor@example.org\r\nBcc: victim@example.com"

	tests := map[string]func(message *Message){
		"from":     func(message *Message) { message.From = address },
		"to":       func(message *Message) { message.To = []string{address} },
		"no to":    func(message *Message) { message.To = nil },
		"reply to": func(message *Message) { message.ReplyTo = address },
	}

	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			message := testMessage()
			change(message)

			_, err := compose(message)
			if err == nil {
				t.Fatal("accepted an invalid address")
			}

			if name == "reply to" && strings.Contains(err.Error(), "visitor") {
				t.Errorf("the error contains the address: %v", err)
			}
		})
	}
}
