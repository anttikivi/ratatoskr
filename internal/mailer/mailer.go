// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

// Package mailer sends emails over SMTP.
package mailer

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/anttikivi/ratatoskr/internal/config"
	"github.com/wneessen/go-mail"
	"github.com/wneessen/go-mail/smtp"
)

var (
	errAuthMechanism = errors.New("the server supports neither the PLAIN nor the LOGIN mechanism")
	errNoSTARTTLS    = errors.New("the server does not support STARTTLS")
	errReplyTo       = errors.New("invalid Reply-To address")
)

// Message is the content of an email. At least one of Text and HTML should be
// set. If both are, they are sent as alternatives of each other.
type Message struct {
	From string
	// ReplyTo is optional.
	ReplyTo string
	// Subject is written on a single line, with each sequence of whitespace
	// replaced with one space.
	Subject string
	Text    string
	HTML    string
	To      []string
}

// Mailer sends emails through one SMTP server. Each email uses its own
// connection, so a Mailer can be used concurrently.
type Mailer struct {
	tlsConfig *tls.Config
	// heloName is the name that the client introduces itself with.
	heloName string
	cfg      config.SMTP
}

// envelope is an encoded email with the addresses for the SMTP commands.
type envelope struct {
	from string
	to   []string
	data []byte
	// ascii is true if all of the headers and addresses are in ASCII.
	ascii bool
}

// New creates a mailer for the server in cfg, which must come from config.Load.
// It does not connect to the server.
func New(cfg *config.SMTP) (*Mailer, error) {
	heloName := cfg.HeloName
	if heloName == "" {
		var err error

		heloName, err = os.Hostname()
		if err != nil {
			return nil, fmt.Errorf("failed to get the hostname: %w", err)
		}
	}

	return &Mailer{
		tlsConfig: &tls.Config{ //nolint:exhaustruct_v5 // use defaults
			ServerName: cfg.Host,
			MinVersion: tls.VersionTLS12,
		},
		heloName: heloName,
		cfg:      *cfg,
	}, nil
}

// Send sends the message to all of its recipients, or to none if the server
// rejects any of them. It returns nil if and only if the server has accepted
// the message, and a *DeliveryError if the server could not be reached or did
// not accept the message. The errors contain neither the content of the message
// nor the credentials.
//
// The SMTP timeout limits the whole exchange with the server. Send never tries
// again, as the server may have accepted a message even if its reply was lost.
func (m *Mailer) Send(ctx context.Context, message *Message) error {
	env, err := compose(message)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, time.Duration(m.cfg.Timeout))
	defer cancel()

	var dialer net.Dialer

	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(m.cfg.Host, strconv.Itoa(m.cfg.Port)))
	if err != nil {
		return newDeliveryError(ctx, stageConnect, err)
	}

	defer conn.Close() //nolint:errcheck // the outcome is already known

	// The SMTP client does not know about the context. Closing the connection
	// interrupts it regardless of what it is waiting for. This closes the TCP
	// connection because closing a TLS connection can block.
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close() //nolint:errcheck // only interrupts the exchange
	})
	defer stop()

	client, err := m.openSession(ctx, conn)
	if err != nil {
		return err
	}

	err = transmit(ctx, client, env)
	if err != nil {
		return err
	}

	// The server has already taken the responsibility for the message.
	_ = client.Quit() //nolint:errcheck // see above

	return nil
}

// openSession does everything that is needed on a new connection before sending
// a message: the greetings, encryption, and authentication.
func (m *Mailer) openSession(ctx context.Context, conn net.Conn) (*smtp.Client, error) {
	if m.cfg.TLSMode == "implicit" {
		tlsConn := tls.Client(conn, m.tlsConfig)

		err := tlsConn.HandshakeContext(ctx)
		if err != nil {
			return nil, newDeliveryError(ctx, stageTLS, err)
		}

		conn = tlsConn
	}

	client, err := smtp.NewClient(conn, m.cfg.Host)
	if err != nil {
		return nil, newDeliveryError(ctx, stageGreeting, err)
	}

	err = client.Hello(m.heloName)
	if err != nil {
		return nil, newDeliveryError(ctx, stageHello, err)
	}

	if m.cfg.TLSMode != "implicit" && m.cfg.TLSMode != "none" {
		ok, _ := client.Extension("STARTTLS")
		if !ok {
			return nil, newDeliveryError(ctx, stageSTARTTLS, errNoSTARTTLS)
		}

		err = client.StartTLS(m.tlsConfig)
		if err != nil {
			return nil, newDeliveryError(ctx, stageSTARTTLS, err)
		}
	}

	if m.cfg.Username != "" {
		err = m.authenticate(client)
		if err != nil {
			return nil, newDeliveryError(ctx, stageAuth, err)
		}
	}

	return client, nil
}

// authenticate logs in with the first mechanism that the server supports. The
// connection is always encrypted at this point, as the config does not allow
// credentials without TLS and the mechanisms check it as well.
func (m *Mailer) authenticate(client *smtp.Client) error {
	_, params := client.Extension("AUTH")
	mechanisms := strings.Fields(strings.ToUpper(params))

	var auth smtp.Auth

	switch {
	case slices.Contains(mechanisms, "PLAIN"):
		auth = smtp.PlainAuth("", m.cfg.Username, m.cfg.Password, m.cfg.Host, false)
	case slices.Contains(mechanisms, "LOGIN"):
		auth = smtp.LoginAuth(m.cfg.Username, m.cfg.Password, m.cfg.Host, false)
	default:
		return errAuthMechanism
	}

	return client.Auth(auth) //nolint:wrapcheck // the caller adds the context
}

// transmit sends one message and waits for the server to accept it.
func transmit(ctx context.Context, client *smtp.Client, env *envelope) error {
	// Asking for SMTPUTF8 when it is not needed could prevent the server from
	// relaying the message to servers that do not support it.
	client.SkipSMTPUTF8(env.ascii)

	err := client.Mail(env.from)
	if err != nil {
		return newDeliveryError(ctx, stageMail, err)
	}

	for _, recipient := range env.to {
		err = client.Rcpt(recipient)
		if err != nil {
			deliveryErr := newDeliveryError(ctx, stageRcpt, err)
			deliveryErr.recipient = recipient

			return deliveryErr
		}
	}

	writer, err := client.Data()
	if err != nil {
		return newDeliveryError(ctx, stageData, err)
	}

	// If this fails, the writer must not be closed, as that would mark the
	// message as complete.
	_, err = writer.Write(env.data)
	if err != nil {
		return newDeliveryError(ctx, stageContent, err)
	}

	err = writer.Close()
	if err != nil {
		return newDeliveryError(ctx, stageReply, err)
	}

	return nil
}

// compose encodes the message.
func compose(message *Message) (*envelope, error) {
	msg := mail.NewMsg(mail.WithNoDefaultUserAgent())

	err := msg.From(message.From)
	if err != nil {
		return nil, fmt.Errorf("invalid sender: %w", err)
	}

	err = msg.To(message.To...)
	if err != nil {
		return nil, fmt.Errorf("invalid recipient: %w", err)
	}

	if message.ReplyTo != "" {
		err = msg.ReplyTo(message.ReplyTo)
		if err != nil {
			// The original error quotes the address.
			return nil, errReplyTo
		}
	}

	// In addition to newlines, this removes the long runs of spaces that
	// go-mail would fold into lines without any visible characters. Some
	// software takes such lines for the end of the headers.
	msg.Subject(strings.Join(strings.Fields(message.Subject), " "))

	if message.Text != "" || message.HTML == "" {
		msg.SetBodyString(mail.TypeTextPlain, message.Text)

		if message.HTML != "" {
			msg.AddAlternativeString(mail.TypeTextHTML, message.HTML)
		}
	} else {
		msg.SetBodyString(mail.TypeTextHTML, message.HTML)
	}

	from, err := msg.GetSender(false)
	if err != nil {
		return nil, fmt.Errorf("failed to get the sender: %w", err)
	}

	to, err := msg.GetRecipients()
	if err != nil {
		return nil, fmt.Errorf("failed to get the recipients: %w", err)
	}

	ascii := isASCII(from + message.ReplyTo + strings.Join(to, ""))
	if ascii {
		// By default, the ID contains the hostname of this machine.
		_, domain, _ := strings.Cut(strings.Trim(from, "<>"), "@")
		msg.SetMessageIDWithValue(rand.Text() + "@" + domain)
	}

	var data bytes.Buffer

	_, err = msg.WriteTo(&data)
	if err != nil {
		return nil, fmt.Errorf("failed to encode the message: %w", err)
	}

	return &envelope{from: from, to: to, data: data.Bytes(), ascii: ascii}, nil
}

func isASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r > '~' })
}
