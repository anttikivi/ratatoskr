// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

// Package submission turns the submissions that the server has accepted into
// emails.
package submission

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/mail"
	"slices"
	"strings"

	"github.com/anttikivi/ratatoskr/internal/config"
	"github.com/anttikivi/ratatoskr/internal/mailer"
	"github.com/anttikivi/ratatoskr/internal/server"
)

// maxAddressLength is the limit for email addresses from RFC 5321, without the
// angle brackets.
const maxAddressLength = 254

var errUnknownEndpoint = errors.New("no templates for the endpoint")

// Sender sends emails.
type Sender interface {
	// Send returns nil only if the message was sent. It returns a
	// *mailer.DeliveryError if the SMTP server did not accept the message. It
	// must limit its own duration. Its errors must not contain the content of
	// the message.
	Send(ctx context.Context, message *mailer.Message) error
}

// Submitter validates submissions, renders them with the templates of their
// endpoint, and sends the results as emails. It implements server.Submitter.
type Submitter struct {
	sender    Sender
	logger    *slog.Logger
	templates map[string]*messageTemplates
}

// New creates a submitter for the endpoints in cfg, which must come from
// config.Load. It fails if any of the templates cannot be read, parsed, or
// rendered.
func New(cfg *config.Config, sender Sender, logger *slog.Logger) (*Submitter, error) {
	templates := make(map[string]*messageTemplates, len(cfg.Endpoints))

	for _, name := range slices.Sorted(maps.Keys(cfg.Endpoints)) {
		endpoint := cfg.Endpoints[name]

		parsed, err := newMessageTemplates(&endpoint)
		if err != nil {
			return nil, fmt.Errorf("endpoint %q: %w", name, err)
		}

		templates[name] = parsed
	}

	return &Submitter{sender: sender, logger: logger, templates: templates}, nil
}

// Submit implements server.Submitter.
func (s *Submitter) Submit(ctx context.Context, name string, endpoint *config.Endpoint, body []byte) error {
	templates, ok := s.templates[name]
	if !ok {
		return fmt.Errorf("%w %q", errUnknownEndpoint, name)
	}

	values, err := decodePayload(endpoint.Members, body)
	if errors.Is(err, errHoneypot) {
		// Bots must not find out that the submission was not sent.
		s.logger.InfoContext(ctx, "submission discarded because of the honeypot", "endpoint", name)

		return nil
	}

	if err != nil {
		return err
	}

	replyTo, err := replyToAddress(endpoint.ReplyToMember, values)
	if err != nil {
		return err
	}

	message, err := templates.render(values)
	if err != nil {
		return err
	}

	message.From = endpoint.From
	message.To = endpoint.To
	message.ReplyTo = replyTo

	// The visitor may close the page before the email has been sent.
	err = s.sender.Send(context.WithoutCancel(ctx), message)
	if err != nil {
		_, ok := errors.AsType[*mailer.DeliveryError](err)
		if ok {
			return fmt.Errorf("%w: %w", server.ErrDelivery, err)
		}

		return fmt.Errorf("failed to send the email: %w", err)
	}

	return nil
}

// replyToAddress returns the address from the member with the given name, or an
// empty string if there is none.
func replyToAddress(member string, values map[string]any) (string, error) {
	// The config ensures that the member is a string if it is set.
	value, _ := values[member].(string) //nolint:errcheck,revive // see above

	address := strings.TrimSpace(value)
	if address == "" {
		return "", nil
	}

	// Comparing the result excludes everything else that the parser accepts,
	// such as display names, comments, and quoted strings. Non-ASCII addresses
	// would require support from all of the mail servers on the way.
	parsed, err := mail.ParseAddress(address)
	if err != nil || parsed.Address != address || len(address) > maxAddressLength || !isASCII(address) {
		return "", memberError(member, "must be a single plain email address")
	}

	return address, nil
}

func isASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r > '~' })
}
