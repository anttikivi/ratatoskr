// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package submission

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"github.com/anttikivi/ratatoskr/internal/config"
	"github.com/anttikivi/ratatoskr/internal/mailer"
	"github.com/anttikivi/ratatoskr/internal/server"
)

const (
	// maxSubjectLength ensures that the subject fits within the maximum length
	// of a line in an email, which is 998 bytes, even if it cannot be folded.
	maxSubjectLength = 900
	// sampleString is a valid value for all strings, including Reply-To
	// addresses.
	sampleString = "sample@example.com"
	// missingKey makes the templates fail if they use an unknown member.
	missingKey = "missingkey=error"
)

var (
	errMemberType = errors.New("unknown type")
	errTemplate   = errors.New("failed to render the template")
	// executionErrorPrefix matches the part of the errors from executing a
	// template that tells where in the template the error happened.
	executionErrorPrefix = regexp.MustCompile(`^template: (\w+:\d+(?::\d+)?):`)
)

// messageTemplates contains the templates of an endpoint. The text and html
// templates are nil if they are not configured.
type messageTemplates struct {
	subject executor
	text    executor
	html    executor
}

// executor is the common interface of the text and HTML templates.
type executor interface {
	Execute(w io.Writer, data any) error
}

// newMessageTemplates parses the templates of the endpoint and checks that they
// can be rendered.
func newMessageTemplates(endpoint *config.Endpoint) (*messageTemplates, error) {
	templates := &messageTemplates{subject: nil, text: nil, html: nil}

	subject, err := template.New("subject").Option(missingKey).Parse(endpoint.SubjectTemplate)
	if err != nil {
		return nil, fmt.Errorf("invalid subject template: %w", err)
	}

	templates.subject = subject

	if endpoint.TextTemplate != "" {
		data, err := os.ReadFile(filepath.Clean(endpoint.TextTemplate))
		if err != nil {
			return nil, fmt.Errorf("failed to read the text template: %w", err)
		}

		templates.text, err = template.New("text").Option(missingKey).Parse(string(data))
		if err != nil {
			return nil, fmt.Errorf("invalid text template: %w", err)
		}
	}

	if endpoint.HTMLTemplate != "" {
		data, err := os.ReadFile(filepath.Clean(endpoint.HTMLTemplate))
		if err != nil {
			return nil, fmt.Errorf("failed to read the HTML template: %w", err)
		}

		templates.html, err = parseHTML(string(data))
		if err != nil {
			return nil, err
		}
	}

	for _, sample := range sampleValues(endpoint.Members) {
		_, err := templates.execute(sample)
		if err != nil {
			return nil, fmt.Errorf("the templates do not work with a valid submission: %w", err)
		}
	}

	return templates, nil
}

// render creates the content of the email from the submitted values. The errors
// do not contain any of them.
func (t *messageTemplates) render(values map[string]any) (*mailer.Message, error) {
	message, err := t.execute(values)
	if err == nil || errors.Is(err, server.ErrInvalidPayload) {
		return message, err
	}

	// The full error can quote the values.
	match := executionErrorPrefix.FindStringSubmatch(errors.Unwrap(err).Error())
	if match == nil {
		return nil, errTemplate
	}

	return nil, fmt.Errorf("%w at %s", errTemplate, match[1])
}

// execute runs the templates. Errors other than server.ErrInvalidPayload wrap
// the original error from the template, which can contain values.
func (t *messageTemplates) execute(values map[string]any) (*mailer.Message, error) {
	var subject, text, html strings.Builder

	err := t.subject.Execute(&subject, values)
	if err != nil {
		return nil, fmt.Errorf("subject template: %w", err)
	}

	// The config does not allow newlines in the template itself, and the
	// samples would reveal most of the other ways that it could produce them.
	if strings.ContainsAny(subject.String(), "\r\n") {
		return nil, fmt.Errorf("%w: newline in the subject", server.ErrInvalidPayload)
	}

	if subject.Len() > maxSubjectLength {
		return nil, fmt.Errorf(
			"%w: the subject is %d bytes long, but the maximum is %d",
			server.ErrInvalidPayload,
			subject.Len(),
			maxSubjectLength,
		)
	}

	if t.text != nil {
		err = t.text.Execute(&text, values)
		if err != nil {
			return nil, fmt.Errorf("text template: %w", err)
		}
	}

	if t.html != nil {
		err = t.html.Execute(&html, values)
		if err != nil {
			return nil, fmt.Errorf("HTML template: %w", err)
		}
	}

	return &mailer.Message{
		From:    "",
		ReplyTo: "",
		Subject: subject.String(),
		Text:    text.String(),
		HTML:    html.String(),
		To:      nil,
	}, nil
}

// sampleValues returns values of valid submissions for finding mistakes in the
// templates before the first real submission. As a template can use a member
// only when another one is or is not set, the samples include one with only the
// required members, one with all members, and for each optional member, one
// with only it added to the required ones and one with only it left out.
//
// All of the samples are possible submissions, so a template that fails with
// them would also fail in use.
func sampleValues(members map[string]config.EndpointMember) []map[string]any {
	minimal := make(map[string]any, len(members))
	full := make(map[string]any, len(members))

	var optional []string

	for _, name := range slices.Sorted(maps.Keys(members)) {
		member := members[name]
		if member.Honeypot {
			continue
		}

		minimal[name] = minimalSample(&member)
		full[name] = fullSample(&member)

		if !member.Required {
			optional = append(optional, name)
		}
	}

	samples := make([]map[string]any, 0, 2+2*len(optional)) //nolint:mnd // see above
	samples = append(samples, minimal, full)

	for _, name := range optional {
		added := maps.Clone(minimal)
		added[name] = full[name]

		omitted := maps.Clone(full)
		omitted[name] = minimal[name]

		samples = append(samples, added, omitted)
	}

	return samples
}

// minimalSample returns the value with the least content that is valid for the
// member.
func minimalSample(member *config.EndpointMember) any {
	if !member.Required || member.Type == config.MemberTypeInt {
		return zeroValue(member.Type)
	}

	if member.Type == config.MemberTypeObjects {
		return sampleValues(member.Members)[:1]
	}

	return fullSample(member)
}

// fullSample returns a nonzero value for the member.
func fullSample(member *config.EndpointMember) any {
	switch member.Type {
	case config.MemberTypeBool:
		return true
	case config.MemberTypeInt:
		return 1
	case config.MemberTypeObjects:
		return sampleValues(member.Members)
	case config.MemberTypeString:
		return sampleString
	default:
		return nil
	}
}
