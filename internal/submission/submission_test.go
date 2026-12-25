// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package submission //nolint:testpackage // test the validation and the templates directly

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/anttikivi/ratatoskr/internal/config"
	"github.com/anttikivi/ratatoskr/internal/mailer"
	"github.com/anttikivi/ratatoskr/internal/server"
)

const (
	// secret is a part of the submitted values that must not be in any errors.
	secret = "SECRET"

	contactText = `Nimi: {{.name}}
Sähköposti: {{.email}}
{{if .phone}}Puhelin: {{.phone}}
{{end}}Viesti:
{{.message}}
{{range .rentalItems}}{{.count}} kpl {{.name}}
{{end}}`
	contactHTML = `<h1>{{.name}}</h1><p>{{.message}}</p>` +
		`{{with .rentalItems}}<ul>{{range .}}<li>{{.count}} kpl {{.name}}</li>{{end}}</ul>{{end}}`
)

var errTest = errors.New("test error")

// senderFunc is a Sender that calls itself.
type senderFunc func(ctx context.Context, message *mailer.Message) error

func (f senderFunc) Send(ctx context.Context, message *mailer.Message) error {
	return f(ctx, message)
}

//nolint:exhaustruct_v5 // use defaults
func testMembers() map[string]config.EndpointMember {
	return map[string]config.EndpointMember{
		"name":    {Type: config.MemberTypeString, Required: true},
		"email":   {Type: config.MemberTypeString, Required: true},
		"phone":   {Type: config.MemberTypeString},
		"message": {Type: config.MemberTypeString, Required: true},
		"consent": {Type: config.MemberTypeBool, Required: true},
		"website": {Type: config.MemberTypeString, Honeypot: true},
		"rentalItems": {Type: config.MemberTypeObjects, Members: map[string]config.EndpointMember{
			"count": {Type: config.MemberTypeInt, Required: true},
			"name":  {Type: config.MemberTypeString, Required: true},
			"note":  {Type: config.MemberTypeString},
		}},
	}
}

// writeFile writes a temporary file and returns its path.
func writeFile(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "template")

	err := os.WriteFile(path, []byte(content), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func testEndpoint(t *testing.T) *config.Endpoint {
	t.Helper()

	return &config.Endpoint{ //nolint:exhaustruct_v5 // the submitter does not use the other settings
		From:            "Lomake <sender@example.com>",
		To:              []string{"recipient@example.com"},
		SubjectTemplate: "Uusi yhteydenottopyyntö: {{.name}}",
		TextTemplate:    writeFile(t, contactText),
		HTMLTemplate:    writeFile(t, contactHTML),
		ReplyToMember:   "email",
		Members:         testMembers(),
	}
}

// newTestSubmitter returns a submitter for the endpoint "contact" and the output
// of its logger.
func newTestSubmitter(t *testing.T, endpoint *config.Endpoint, sender senderFunc) (*Submitter, *bytes.Buffer) {
	t.Helper()

	var output bytes.Buffer

	cfg := &config.Config{ //nolint:exhaustruct_v5 // the submitter does not use the other settings
		Endpoints: map[string]config.Endpoint{"contact": *endpoint},
	}

	submitter, err := New(cfg, sender, slog.New(slog.NewTextHandler(&output, nil)))
	if err != nil {
		t.Fatal(err)
	}

	return submitter, &output
}

// submit sends the body to the endpoint and returns the sent message, or nil if
// nothing was sent, and the error, which it checks for submitted values.
func submit(t *testing.T, endpoint *config.Endpoint, body string) (*mailer.Message, error) {
	t.Helper()

	var sent *mailer.Message

	submitter, output := newTestSubmitter(t, endpoint, func(_ context.Context, message *mailer.Message) error {
		sent = message

		return nil
	})

	err := submitter.Submit(t.Context(), "contact", endpoint, []byte(body))
	if err != nil {
		output.WriteString(err.Error()) //nolint:revive // never fails

		if sent != nil {
			t.Error("sent a message for a submission that failed")
		}
	}

	if strings.Contains(output.String(), secret) {
		t.Errorf("submitted values in the output: %s", output)
	}

	return sent, err
}

// payload returns a valid submission with the given JSON added to the start of
// the object.
func payload(extra string) string {
	return `{` + extra +
		`"name":"Väinö SECRET","email":"SECRET@example.org","message":"Hei <b>\nSECRET","consent":true}`
}

func TestSubmit(t *testing.T) {
	t.Parallel()

	got, err := submit(t, testEndpoint(t), payload(
		`"website":"","phone":"040","rentalItems":[{"count":2,"name":"Tuoli & pöytä"},{"count":0,"name":"Teltta"}],`,
	))
	if err != nil {
		t.Fatal(err)
	}

	want := &mailer.Message{
		From:    "Lomake <sender@example.com>",
		To:      []string{"recipient@example.com"},
		ReplyTo: "SECRET@example.org",
		Subject: "Uusi yhteydenottopyyntö: Väinö SECRET",
		Text: "Nimi: Väinö SECRET\nSähköposti: SECRET@example.org\nPuhelin: 040\nViesti:\nHei <b>\nSECRET\n" +
			"2 kpl Tuoli & pöytä\n0 kpl Teltta\n",
		HTML: "<h1>Väinö SECRET</h1><p>Hei &lt;b&gt;\nSECRET</p>" +
			"<ul><li>2 kpl Tuoli &amp; pöytä</li><li>0 kpl Teltta</li></ul>",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("unexpected message:\n got %+v\nwant %+v", got, want)
	}
}

func TestSubmitWithoutOptionalMembers(t *testing.T) {
	t.Parallel()

	got, err := submit(t, testEndpoint(t), payload(""))
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(got.Text, "Puhelin") || strings.Contains(got.Text, "kpl") || strings.Contains(got.HTML, "ul") {
		t.Errorf("unexpected content for missing members: %+v", got)
	}
}

//nolint:goconst // repeating the names is clearer
func TestDecodePayloadValues(t *testing.T) {
	t.Parallel()

	members := map[string]config.EndpointMember{
		"string":   {Type: config.MemberTypeString, Required: false, Honeypot: false, Members: nil},
		"bool":     {Type: config.MemberTypeBool, Required: false, Honeypot: false, Members: nil},
		"int":      {Type: config.MemberTypeInt, Required: false, Honeypot: false, Members: nil},
		"required": {Type: config.MemberTypeInt, Required: true, Honeypot: false, Members: nil},
		"honeypot": {Type: config.MemberTypeString, Required: false, Honeypot: true, Members: nil},
	}
	members["objects"] = config.EndpointMember{
		Type:     config.MemberTypeObjects,
		Required: false,
		Honeypot: false,
		Members: map[string]config.EndpointMember{
			"string": members["string"], "bool": members["bool"], "int": members["int"],
		},
	}

	tests := map[string]struct {
		want map[string]any
		body string
	}{
		"missing": {
			body: ` {"required": 0} `,
			want: map[string]any{
				"string": "", "bool": false, "int": 0, "required": 0, "objects": []map[string]any{},
			},
		},
		"zero": {
			body: `{"string":"","bool":false,"int":0,"required":0,"objects":[],"honeypot":""}`,
			want: map[string]any{
				"string": "", "bool": false, "int": 0, "required": 0, "objects": []map[string]any{},
			},
		},
		"set": {
			body: `{"string":" \u00e4\n","bool":true,"int":-5,"required":1,` +
				`"objects":[{},{"string":"a","bool":true,"int":3}]}`,
			want: map[string]any{
				"string": " ä\n", "bool": true, "int": -5, "required": 1, "objects": []map[string]any{
					{"string": "", "bool": false, "int": 0},
					{"string": "a", "bool": true, "int": 3},
				},
			},
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := decodePayload(members, []byte(test.body))
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("expected %#v, got %#v", test.want, got)
			}
		})
	}
}

func TestSubmitInvalidPayload(t *testing.T) {
	t.Parallel()

	const (
		object    = "expected a JSON object"
		malformed = "malformed JSON"
		duplicate = "duplicate member name"

		others  = `"email":"a@example.org","message":"SECRET"`
		base    = `{"name":"SECRET",` + others
		valid   = base + `,"consent":true`
		subject = `{` + others + `,"consent":true,"name":`
		items   = valid + `,"rentalItems":`
		item    = `{"count":1,"name":"SECRET"`
	)

	tests := map[string]struct {
		body string
		want string
	}{
		"empty":                   {``, object},
		"null":                    {`null`, object},
		"array":                   {`[` + valid + `}]`, object},
		"string":                  {`"SECRET"`, object},
		"malformed":               {`{"name": SECRET}`, malformed + " after byte 9"},
		"malformed name":          {`{SECRET: 1}`, malformed},
		"unterminated":            {valid, malformed},
		"invalid UTF-8":           {valid + `,"phone":"` + "\xff" + `"}`, malformed},
		"trailing object":         {valid + `}{}`, malformed},
		"trailing garbage":        {valid + `} SECRET`, malformed},
		"duplicate":               {valid + `,"name":"SECRET"}`, duplicate},
		"duplicate, escaped":      {valid + `,"\u006eame":"SECRET"}`, duplicate},
		"duplicate, unknown":      {valid + `,"SECRET":1,"SECRET":1}`, duplicate},
		"duplicate, nested":       {items + `[` + item + `,"name":"b"}]}`, duplicate},
		"unknown":                 {valid + `,"SECRET":"SECRET"}`, "unknown member"},
		"unknown, different case": {valid + `,"Phone":"SECRET"}`, "unknown member"},
		"unknown, nested":         {items + `[` + item + `,"SECRET":1}]}`, `"rentalItems[0]" has an unknown member`},
		"missing":                 {`{` + others + `,"consent":true}`, `"name" is required`},
		"empty string":            {subject + `""}`, `"name" is required but empty`},
		"whitespace string":       {subject + `" \n\t\u00a0"}`, `"name" is required but empty`},
		"missing consent":         {base + `}`, `"consent" is required`},
		"no consent":              {base + `,"consent":false}`, `"consent" is required but false`},
		"null string":             {valid + `,"phone":null}`, `"phone" must be a string`},
		"null bool":               {base + `,"consent":null}`, `"consent" must be`},
		"null objects":            {items + `null}`, `"rentalItems" must be an array`},
		"null item":               {items + `[` + item + `},null]}`, `"rentalItems[1]" must be an object`},
		"null honeypot":           {valid + `,"website":null}`, `"website" must be a string`},
		"number as string":        {valid + `,"phone":40}`, `"phone" must be a string`},
		"string as bool":          {base + `,"consent":"SECRET"}`, `"consent" must be a boolean`},
		"number as bool":          {base + `,"consent":1}`, `"consent" must be a boolean`},
		"object as array":         {items + item + `}}`, `"rentalItems" must be an array`},
		"string as item":          {items + `["SECRET"]}`, `"rentalItems[0]" must be an object`},
		"bool as honeypot":        {valid + `,"website":true}`, `"website" must be a string`},
		"nested missing":          {items + `[{"count":1}]}`, `"rentalItems[0].name" is required`},
		"nested empty":            {items + `[{"count":1,"name":" "}]}`, `"rentalItems[0].name" is required but empty`},
		"nested null":             {items + `[{"count":null,"name":"a"}]}`, `"rentalItems[0].count" must be`},
		"nested string as int":    {items + `[{"count":"5","name":"a"}]}`, `"rentalItems[0].count" must be an integer`},
		"nested fraction":         {items + `[{"count":1.5,"name":"a"}]}`, `"rentalItems[0].count" must be an integer`},
		"nested overflow":         {items + `[{"count":99999999999999999999,"name":"a"}]}`, "must be an integer"},
		"newline in subject":      {subject + `"SECRET\nBcc: a@example.com"}`, "newline in the subject"},
		"CR in subject":           {subject + `"SECRET\r"}`, "newline in the subject"},
		"long subject":            {subject + `"` + strings.Repeat(secret, 200) + `"}`, "the subject is"},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := submit(t, testEndpoint(t), test.body)
			if !errors.Is(err, server.ErrInvalidPayload) || !strings.Contains(err.Error(), test.want) {
				t.Errorf("expected an invalid payload error with %q, got: %v", test.want, err)
			}
		})
	}
}

func TestSubmitRequiredObjects(t *testing.T) {
	t.Parallel()

	endpoint := testEndpoint(t)
	items := endpoint.Members["rentalItems"]
	items.Required = true
	endpoint.Members["rentalItems"] = items

	for _, extra := range []string{"", `"rentalItems":[],`} {
		_, err := submit(t, endpoint, payload(extra))
		if !errors.Is(err, server.ErrInvalidPayload) || !strings.Contains(err.Error(), `"rentalItems" is required`) {
			t.Errorf("expected an error for %q, got: %v", extra, err)
		}
	}

	_, err := submit(t, endpoint, payload(`"rentalItems":[{"count":1,"name":"a"}],`))
	if err != nil {
		t.Error(err)
	}
}

func TestSubmitHoneypot(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"valid":             payload(`"website":"SECRET",`),
		"whitespace":        payload(`"website":" ",`),
		"otherwise invalid": `{"website":"SECRET","consent":false,"SECRET":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			endpoint := testEndpoint(t)
			submitter, output := newTestSubmitter(t, endpoint, func(context.Context, *mailer.Message) error {
				t.Error("sent a message")

				return nil
			})

			err := submitter.Submit(t.Context(), "contact", endpoint, []byte(body))
			if err != nil {
				t.Errorf("expected success, got: %v", err)
			}

			log := output.String()
			if !strings.Contains(log, "discarded") || !strings.Contains(log, "endpoint=contact") ||
				strings.Contains(log, secret) {
				t.Errorf("unexpected log: %s", log)
			}
		})
	}
}

func TestSubmitReplyTo(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		value string // JSON
		want  string
		valid bool
	}{
		"plain":           {`"SECRET.a+b@example.org"`, "SECRET.a+b@example.org", true},
		"spaces around":   {`" a@example.org "`, "a@example.org", true},
		"empty":           {`""`, "", true},
		"whitespace":      {`"  "`, "", true},
		"no domain":       {`"SECRET"`, "", false},
		"display name":    {`"SECRET <a@example.org>"`, "", false},
		"angle brackets":  {`"<SECRET@example.org>"`, "", false},
		"comment":         {`"SECRET@example.org (a)"`, "", false},
		"quoted":          {`"\"SECRET a\"@example.org"`, "", false},
		"several":         {`"SECRET@example.org, b@example.org"`, "", false},
		"group":           {`"SECRET: a@example.org;"`, "", false},
		"added header":    {`"SECRET@example.org\r\nBcc: b@example.org"`, "", false},
		"folded newline":  {`"SECRET@example.org\r\n , b@example.org"`, "", false},
		"non-ASCII":       {`"SECRETä@example.org"`, "", false},
		"too long":        {`"` + strings.Repeat("a", 250) + `@example.org"`, "", false},
		"control":         {`"SECRET\u0000@example.org"`, "", false},
		"encoded newline": {`"=?utf-8?q?SECRET=0A?= <a@example.org>"`, "", false},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			endpoint := testEndpoint(t)
			email := endpoint.Members["email"]
			email.Required = false
			endpoint.Members["email"] = email

			got, err := submit(t, endpoint, `{"name":"a","message":"a","consent":true,"email":`+test.value+`}`)

			if !test.valid {
				if !errors.Is(err, server.ErrInvalidPayload) || !strings.Contains(err.Error(), `"email"`) {
					t.Errorf("expected an invalid payload error, got: %v", err)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if got.ReplyTo != test.want {
				t.Errorf("expected %q, got %q", test.want, got.ReplyTo)
			}
		})
	}
}

func TestSubmitSenderErrors(t *testing.T) {
	t.Parallel()

	endpoint := testEndpoint(t)

	for sendErr, want := range map[error]error{
		new(mailer.DeliveryError): server.ErrDelivery,
		errTest:                   errTest,
	} {
		submitter, _ := newTestSubmitter(t, endpoint, func(context.Context, *mailer.Message) error { return sendErr })

		err := submitter.Submit(t.Context(), "contact", endpoint, []byte(payload("")))
		if !errors.Is(err, want) || errors.Is(err, server.ErrInvalidPayload) ||
			errors.Is(err, server.ErrDelivery) != errors.Is(want, server.ErrDelivery) {
			t.Errorf("expected %v, got: %v", want, err)
		}
	}
}

func TestSubmitDetachesFromRequest(t *testing.T) {
	t.Parallel()

	endpoint := testEndpoint(t)
	ctx, cancel := context.WithCancel(t.Context())
	submitter, _ := newTestSubmitter(t, endpoint, func(ctx context.Context, _ *mailer.Message) error {
		cancel()

		return ctx.Err()
	})

	err := submitter.Submit(ctx, "contact", endpoint, []byte(payload("")))
	if err != nil {
		t.Errorf("sending depends on the request: %v", err)
	}
}

func TestSubmitUnknownEndpoint(t *testing.T) {
	t.Parallel()

	endpoint := testEndpoint(t)
	submitter, _ := newTestSubmitter(t, endpoint, nil)

	err := submitter.Submit(t.Context(), "other", endpoint, []byte(payload("")))
	if !errors.Is(err, errUnknownEndpoint) {
		t.Errorf("unexpected error: %v", err)
	}
}

// A template can still fail with values that the samples do not cover.
func TestSubmitTemplateError(t *testing.T) {
	t.Parallel()

	endpoint := testEndpoint(t)
	endpoint.TextTemplate = writeFile(t, "\n"+`{{if eq .phone "SECRET"}}{{index .rentalItems .phone}}{{end}}`)

	_, err := submit(t, endpoint, payload(`"phone":"SECRET",`))
	if !errors.Is(err, errTemplate) || errors.Is(err, server.ErrInvalidPayload) ||
		!strings.Contains(err.Error(), "text:2:") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestNewRejectsInvalidTemplates(t *testing.T) {
	t.Parallel()

	subject := func(template string) func(t *testing.T, endpoint *config.Endpoint) {
		return func(_ *testing.T, endpoint *config.Endpoint) { endpoint.SubjectTemplate = template }
	}
	text := func(template string) func(t *testing.T, endpoint *config.Endpoint) {
		return func(t *testing.T, endpoint *config.Endpoint) {
			t.Helper()

			endpoint.TextTemplate = writeFile(t, template)
		}
	}
	html := func(template string) func(t *testing.T, endpoint *config.Endpoint) {
		return func(t *testing.T, endpoint *config.Endpoint) {
			t.Helper()

			endpoint.HTMLTemplate = writeFile(t, template)
		}
	}

	const unknown = "unknown"

	tests := map[string]struct {
		change func(t *testing.T, endpoint *config.Endpoint)
		want   string
	}{
		"missing text": {func(_ *testing.T, endpoint *config.Endpoint) {
			endpoint.TextTemplate = "/nonexistent/message.txt"
		}, "/nonexistent/message.txt"},
		"missing HTML": {func(_ *testing.T, endpoint *config.Endpoint) {
			endpoint.HTMLTemplate = "/nonexistent/message.html"
		}, "/nonexistent/message.html"},
		"subject syntax":           {subject("{{.name"), "subject"},
		"text syntax":              {text("{{if}}"), "text"},
		"HTML syntax":              {html("{{end}}"), "HTML"},
		"HTML context":             {html(`{{if .phone}}<a href="{{end}}{{.name}}`), "HTML"},
		"unknown in subject":       {subject("{{.unknown}}"), unknown},
		"unknown in text":          {text("{{.unknown}}"), unknown},
		"unknown in HTML":          {html("{{.unknown}}"), unknown},
		"unknown if set":           {text("{{if .phone}}{{.unknown}}{{end}}"), unknown},
		"unknown if not set":       {text("{{if .phone}}{{else}}{{.unknown}}{{end}}"), unknown},
		"unknown if only one set":  {text("{{if .rentalItems}}{{else if .phone}}{{.unknown}}{{end}}"), unknown},
		"unknown if all but one":   {text("{{if .phone}}{{if not .rentalItems}}{{.unknown}}{{end}}{{end}}"), unknown},
		"unknown in range":         {text("{{range .rentalItems}}{{.unknown}}{{end}}"), unknown},
		"unknown in range, nested": {text("{{range .rentalItems}}{{if not .note}}{{.unknown}}{{end}}{{end}}"), unknown},
		"honeypot":                 {text("{{.website}}"), "website"},
		"index of optional":        {text("{{(index .rentalItems 0).name}}"), "index"},
		"newline in subject":       {subject(`{{"\n"}}`), "newline"},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			endpoint := testEndpoint(t)
			test.change(t, endpoint)

			cfg := &config.Config{ //nolint:exhaustruct_v5 // the submitter does not use the other settings
				Endpoints: map[string]config.Endpoint{"contact": *testEndpoint(t), "broken": *endpoint},
			}

			_, err := New(cfg, nil, slog.New(slog.DiscardHandler))
			if err == nil || !strings.Contains(err.Error(), `endpoint "broken"`) ||
				!strings.Contains(err.Error(), test.want) {
				t.Errorf("expected an error with %q, got: %v", test.want, err)
			}
		})
	}
}

// The samples must not cause errors for templates that work with all valid
// submissions.
func TestNewAcceptsGuardedTemplates(t *testing.T) {
	t.Parallel()

	endpoint := testEndpoint(t)
	items := endpoint.Members["rentalItems"]
	items.Required = true
	endpoint.Members["rentalItems"] = items
	endpoint.TextTemplate = writeFile(t, `{{(index .rentalItems 0).name}}{{slice .name 0 1}}`+
		`{{if gt (len .rentalItems) 100}}{{(index .rentalItems 100).name}}{{end}}`)

	_, err := submit(t, endpoint, payload(`"rentalItems":[{"count":1,"name":"a"}],`))
	if err != nil {
		t.Error(err)
	}
}
