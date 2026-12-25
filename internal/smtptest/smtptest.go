// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

// Package smtptest provides a fake SMTP server for tests.
package smtptest

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/http/httptest"
	"net/mail"
	"net/textproto"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The credentials that the server accepts.
const (
	Username = "test-user"
	Password = "test-password"
)

// The steps for Server.Reply that are not commands.
const (
	// StepGreeting is the start of a connection.
	StepGreeting = "greeting"
	// StepMessage is the end of the message, before the final reply.
	StepMessage = "message"
)

// Disconnect makes the server close the connection when it is returned from
// Server.Reply.
const Disconnect = "disconnect"

// maxDuration only stops connections of tests that hang.
const maxDuration = time.Minute

// Server is a fake SMTP server listening on a local port. The exported fields
// must not be changed after calling Start.
type Server struct {
	// Reply optionally overrides the replies. It is called with one of the
	// steps or with the command from the client. An empty string selects the
	// default reply. Blocking makes the server stall.
	Reply func(step string) string
	// TLSConfig is used if the TLS mode is not "none".
	TLSConfig *tls.Config
	// Roots contains the certificate of the server.
	Roots    *x509.CertPool
	listener net.Listener
	mode     string
	// Auth contains the authentication mechanisms to advertise. If it is empty,
	// clients do not need to authenticate.
	Auth     string
	messages []*Message
	commands []string
	mu       sync.Mutex
}

// Message is an email that the server has accepted.
type Message struct {
	Header mail.Header
	// From and To contain the addresses from the SMTP commands.
	From string
	// Subject is the decoded subject.
	Subject string
	// Text and HTML are the decoded bodies.
	Text string
	HTML string
	Raw  string
	To   []string
}

type session struct {
	server        *Server
	conn          net.Conn
	text          *textproto.Conn
	message       Message
	encrypted     bool
	authenticated bool
}

// New creates a server that uses the given TLS mode from the config. It must be
// started with Start.
func New(t *testing.T, mode string) *Server {
	t.Helper()

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	// This is the easiest way to get a certificate.
	certServer := httptest.NewTLSServer(nil)
	certServer.Close()

	roots := x509.NewCertPool()
	roots.AddCert(certServer.Certificate())

	return &Server{ //nolint:exhaustruct_v5 // use defaults
		listener:  listener,
		mode:      mode,
		TLSConfig: &tls.Config{Certificates: certServer.TLS.Certificates}, //nolint:exhaustruct_v5 // use defaults
		Roots:     roots,
	}
}

// Start makes the server accept connections. The server is closed when the test
// finishes.
func (s *Server) Start(t *testing.T) {
	t.Helper()

	var wg sync.WaitGroup

	wg.Go(func() {
		for {
			conn, err := s.listener.Accept()
			if err != nil {
				return
			}

			wg.Go(func() { s.serve(conn) })
		}
	})

	t.Cleanup(func() {
		_ = s.listener.Close() //nolint:errcheck // nothing to do about it

		wg.Wait()
	})
}

// Port returns the port that the server listens on at 127.0.0.1.
func (s *Server) Port() int {
	addr, ok := s.listener.Addr().(*net.TCPAddr)
	if !ok {
		return 0
	}

	return addr.Port
}

// Messages returns the messages that the server has accepted.
func (s *Server) Messages() []*Message {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.messages)
}

// Commands returns the commands that the server has received.
func (s *Server) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.commands)
}

func (s *Server) serve(conn net.Conn) {
	defer conn.Close() //nolint:errcheck // nothing to do about it

	_ = conn.SetDeadline(time.Now().Add(maxDuration)) //nolint:errcheck // nothing to do about it

	encrypted := s.mode == "implicit"
	if encrypted {
		conn = tls.Server(conn, s.TLSConfig)
	}

	sess := &session{ //nolint:exhaustruct_v5 // use defaults
		server:    s,
		conn:      conn,
		text:      textproto.NewConn(conn),
		encrypted: encrypted,
	}

	if !sess.reply(StepGreeting, "220 localhost ESMTP") {
		return
	}

	for {
		line, err := sess.text.ReadLine()
		if err != nil {
			return
		}

		s.mu.Lock()
		s.commands = append(s.commands, line)
		s.mu.Unlock()

		if !sess.handle(line) {
			return
		}
	}
}

// handle responds to a command and reports whether the session continues.
func (s *session) handle(line string) bool {
	verb, _, _ := strings.Cut(line, " ")

	switch strings.ToUpper(verb) {
	case "EHLO":
		return s.reply(line, s.extensions())
	case "STARTTLS":
		return s.reply(line, "220 ready") && s.startTLS()
	case "AUTH":
		return s.authenticate(line)
	case "MAIL":
		if s.server.Auth != "" && !s.authenticated {
			return s.reply(line, "530 authentication required")
		}

		s.message = Message{From: address(line)} //nolint:exhaustruct_v5 // filled later

		return s.reply(line, "250 ok")
	case "RCPT":
		s.message.To = append(s.message.To, address(line))

		return s.reply(line, "250 ok")
	case "DATA":
		return s.receive(line)
	case "QUIT":
		s.reply(line, "221 bye")

		return false
	default:
		return s.reply(line, "500 unknown command")
	}
}

// reply sends the reply for the step and reports whether the session continues.
func (s *session) reply(step, reply string) bool {
	reply = s.choose(step, reply)

	return reply != Disconnect && s.text.PrintfLine("%s", reply) == nil
}

// choose returns the overridden reply for the step or the default one.
func (s *session) choose(step, reply string) string {
	if s.server.Reply == nil {
		return reply
	}

	override := s.server.Reply(step)
	if override == "" {
		return reply
	}

	return override
}

func (s *session) extensions() string {
	extensions := []string{"localhost", "8BITMIME", "SMTPUTF8"}

	if s.server.mode == "starttls" && !s.encrypted {
		extensions = append(extensions, "STARTTLS")
	}

	if s.encrypted && s.server.Auth != "" {
		extensions = append(extensions, "AUTH "+s.server.Auth)
	}

	last := len(extensions) - 1
	for i := range last {
		extensions[i] = "250-" + extensions[i]
	}

	extensions[last] = "250 " + extensions[last]

	return strings.Join(extensions, "\r\n")
}

func (s *session) startTLS() bool {
	conn := tls.Server(s.conn, s.server.TLSConfig)

	err := conn.HandshakeContext(context.Background())
	if err != nil {
		return false
	}

	s.conn = conn
	s.text = textproto.NewConn(conn)
	s.encrypted = true

	return true
}

func (s *session) authenticate(line string) bool {
	var credentials string

	switch {
	case !s.encrypted:
		return s.reply(line, "538 encryption required")
	case strings.HasPrefix(line, "AUTH PLAIN "):
		credentials = decodeBase64(strings.TrimPrefix(line, "AUTH PLAIN "))
	case line == "AUTH LOGIN":
		credentials = "\x00" + s.prompt("Username:") + "\x00" + s.prompt("Password:")
	default:
		return s.reply(line, "504 unknown mechanism")
	}

	if credentials != "\x00"+Username+"\x00"+Password {
		return s.reply(line, "535 invalid credentials "+credentials)
	}

	s.authenticated = true

	return s.reply(line, "235 ok")
}

// prompt asks for one of the credentials. It returns an empty string if it fails.
func (s *session) prompt(text string) string {
	err := s.text.PrintfLine("334 %s", base64.StdEncoding.EncodeToString([]byte(text)))
	if err != nil {
		return ""
	}

	answer, err := s.text.ReadLine()
	if err != nil {
		return ""
	}

	return decodeBase64(answer)
}

func (s *session) receive(line string) bool {
	reply := s.choose(line, "354 go ahead")
	if reply == Disconnect || s.text.PrintfLine("%s", reply) != nil {
		return false
	}

	if !strings.HasPrefix(reply, "354") {
		return true
	}

	data, err := s.text.ReadDotBytes()
	if err != nil {
		return false
	}

	s.message.Raw = string(data)

	err = s.message.parse()
	if err != nil {
		return s.reply(StepMessage, "554 "+err.Error())
	}

	reply = s.choose(StepMessage, "250 queued")
	if strings.HasPrefix(reply, "250") {
		message := s.message

		s.server.mu.Lock()
		s.server.messages = append(s.server.messages, &message)
		s.server.mu.Unlock()
	}

	return reply != Disconnect && s.text.PrintfLine("%s", reply) == nil
}

// parse decodes the raw message into the other fields.
func (m *Message) parse() error {
	msg, err := mail.ReadMessage(strings.NewReader(m.Raw))
	if err != nil {
		return fmt.Errorf("failed to read the message: %w", err)
	}

	m.Header = msg.Header

	var decoder mime.WordDecoder

	m.Subject, err = decoder.DecodeHeader(msg.Header.Get("Subject"))
	if err != nil {
		return fmt.Errorf("failed to decode the subject: %w", err)
	}

	mediaType, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil {
		return fmt.Errorf("failed to parse the content type: %w", err)
	}

	if mediaType != "multipart/alternative" {
		return m.setBody(mediaType, msg.Header.Get("Content-Transfer-Encoding"), msg.Body)
	}

	reader := multipart.NewReader(msg.Body, params["boundary"])

	for {
		part, err := reader.NextRawPart()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("failed to read a part: %w", err)
		}

		mediaType, _, err := mime.ParseMediaType(part.Header.Get("Content-Type"))
		if err != nil {
			return fmt.Errorf("failed to parse the content type of a part: %w", err)
		}

		err = m.setBody(mediaType, part.Header.Get("Content-Transfer-Encoding"), part)
		if err != nil {
			return err
		}
	}
}

func (m *Message) setBody(mediaType, encoding string, body io.Reader) error {
	if encoding != "quoted-printable" {
		return fmt.Errorf("%w: encoding %q", errors.ErrUnsupported, encoding)
	}

	data, err := io.ReadAll(quotedprintable.NewReader(body))
	if err != nil {
		return fmt.Errorf("failed to decode the body: %w", err)
	}

	text := string(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")))

	switch mediaType {
	case "text/plain":
		m.Text = text
	case "text/html":
		m.HTML = text
	default:
		return fmt.Errorf("%w: media type %q", errors.ErrUnsupported, mediaType)
	}

	return nil
}

// address returns the address between the angle brackets of a command.
func address(line string) string {
	_, rest, _ := strings.Cut(line, "<")
	result, _, _ := strings.Cut(rest, ">")

	return result
}

// decodeBase64 returns an empty string for invalid data.
func decodeBase64(encoded string) string {
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return ""
	}

	return string(decoded)
}
