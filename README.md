# Ratatoskr

Ratatoskr is a small HTTP server that turns contact form submissions from static
websites into emails. A website sends the form as JSON, and Ratatoskr validates
it, fills in your email templates, and sends the result through an SMTP server.
One instance can serve the forms of many websites.

It is for people who run their own server and want working contact forms without
a dynamic website. It works with any SMTP server, needs no database, and stores
no submissions.

- [Installation](#installation)
- [Quick start](#quick-start)
- [Configuration](#configuration)
- [Members and validation](#members-and-validation)
- [Templates](#templates)
- [HTTP API](#http-api)
- [Running in production](#running-in-production)
- [Examples](#examples)

## Installation

Before version 1.0.0, a new minor version (0.x) can contain breaking changes.
The [changelog](CHANGELOG.md) lists them, so read it before upgrading.

### From a release

The [releases](https://github.com/anttikivi/ratatoskr/releases) contain binaries
for Linux on `amd64` and `arm64`. Set the version and the architecture that you
want, and run the rest in an empty directory:

```sh
version=0.1.0
arch=amd64

url="https://github.com/anttikivi/ratatoskr/releases/download/v${version}"
archive="ratatoskr-${version}-linux-${arch}.tar.gz"

curl -fLO "${url}/${archive}"
curl -fLO "${url}/sha256sums.txt"
grep -F "${archive}" sha256sums.txt | sha256sum -c -
```

The last command must print the name of the archive and `OK`. Then extract the
archive and install the program:

```sh
tar -xzf "${archive}"
sudo install -m 755 ratatoskr /usr/local/bin/ratatoskr
ratatoskr version
```

The archive also contains the license of Ratatoskr and the licenses of its
dependencies.

### From source

You need Git, Make, and [Go](https://go.dev/doc/install). The required Go
version is in [`go.mod`](go.mod).

```sh
git clone https://github.com/anttikivi/ratatoskr.git
cd ratatoskr
git checkout v0.1.0
CGO_ENABLED=0 make build VERSION=0.1.0
sudo install -m 755 ratatoskr /usr/local/bin/ratatoskr
```

`VERSION` is what `ratatoskr version` prints. `CGO_ENABLED=0` makes the binary
independent of the system's libraries, like the ones in the releases.

## Quick start

This sends a form to an SMTP test server on your own machine.
[Mailpit](https://mailpit.axllent.org) is one such server. It keeps the emails
and shows them in the browser instead of delivering them:

```sh
mailpit --smtp 127.0.0.1:1025 --listen 127.0.0.1:8025
```

In another terminal, create a directory with two files. The first one is
`config.json`:

```json
{
  "httpAddress": "127.0.0.1:8080",
  "bodyMaxBytes": 65536,
  "rateLimit": { "perIpPerEndpoint": 5, "window": "1m" },
  "smtp": { "host": "127.0.0.1", "port": 1025, "tlsMode": "none" },
  "endpoints": {
    "contact": {
      "token": "change-me",
      "allowedOrigins": ["https://example.com"],
      "from": "Example Website <website@example.com>",
      "to": ["info@example.com"],
      "replyToMember": "email",
      "subjectTemplate": "New message from {{.name}}",
      "textTemplate": "contact.txt",
      "members": {
        "name": { "type": "string", "required": true },
        "email": { "type": "string", "required": true },
        "message": { "type": "string", "required": true }
      }
    }
  }
}
```

The second one is the email template, `contact.txt`:

```
Name: {{.name}}
Email: {{.email}}

{{.message}}
```

Start Ratatoskr in the directory:

```sh
ratatoskr -config config.json
```

Submit a form from a third terminal:

```sh
curl -i http://127.0.0.1:8080/v1/submit/contact \
  -H 'Origin: https://example.com' \
  -H 'X-Ratatoskr-Token: change-me' \
  -H 'Content-Type: application/json' \
  -d '{"name": "Jane Doe", "email": "jane@example.org", "message": "Hello!"}'
```

The response is `205 Reset Content` without a body, and the email is at
<http://127.0.0.1:8025>.

The TLS mode `none` is only for servers like this one. To send real emails, set
the host and the credentials of your SMTP server as described below.

## Configuration

Ratatoskr reads one JSON file when it starts. It does not reload the file or the
templates, so restart it after changing them. It refuses to start if anything in
the file is invalid, which you can [check](#command-line) before restarting.
Unknown and duplicate options are errors, option names are case-sensitive, and
comments are not allowed.

See [`examples/config.json`](examples/config.json) for a complete file.

### Command line

| Command or flag           | Default                      | Description                                                                            |
| ------------------------- | ---------------------------- | -------------------------------------------------------------------------------------- |
| `ratatoskr`               |                              | Starts the server.                                                                     |
| `ratatoskr check`         |                              | Checks the config and the templates and exits, without starting the server. See below. |
| `ratatoskr version`       |                              | Prints the version and exits.                                                          |
| `-config <path>`          | `/etc/ratatoskr/config.json` | Path to the config file.                                                               |
| `-http-address <address>` | from the config file         | Overrides `httpAddress`.                                                               |
| `-log-level <level>`      | from the config file         | Overrides `logLevel`.                                                                  |
| `-h`                      |                              | Lists the flags and exits.                                                             |

A command must be the first argument. The flags are for starting the server and
for `check`.

`ratatoskr check` does everything that a start does before it begins to listen:
it validates the config, reads the password from the variable in `passwordEnv`,
and [renders the templates with samples](#startup-check). It does not listen on
the address, connect to the SMTP server, or write files, so it also works while
Ratatoskr is running. If a start would get as far as listening, it prints one
line and exits with the status 0. Otherwise, it prints the reason to the
standard error and exits with another status.

For checking a config on your own machine, the variable in `passwordEnv` can
have any value, as the check does not use the password:

```sh
SMTP_PASSWORD=unused ratatoskr check -config config.json
```

### Durations

Durations are strings with a number and a unit, such as `"10s"`, `"5m"`, or
`"1h30m"`. The units are `ns`, `us`, `ms`, `s`, `m`, and `h`. Numbers without a
unit are errors.

### Top level

| Option           | Type             | Required | Default  | Description                                                                                                                                                                                                                                                      |
| ---------------- | ---------------- | -------- | -------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `httpAddress`    | string           | yes      |          | Address to listen on, as `host:port`. The host is an IP address or a hostname, or empty for all interfaces, as in `":8080"`. IPv6 addresses need brackets, as in `"[::1]:8080"`. The port is a number from 1 to 65535. Not required if `-http-address` is given. |
| `bodyMaxBytes`   | integer          | yes      |          | Maximum size of a request body in bytes. Must be positive. 65536 is plenty for most forms.                                                                                                                                                                       |
| `rateLimit`      | object           | yes      |          | The [rate limit](#rate-limits).                                                                                                                                                                                                                                  |
| `smtp`           | object           | yes      |          | The [SMTP server](#smtp).                                                                                                                                                                                                                                        |
| `endpoints`      | object           | yes      |          | The [endpoints](#endpoints) by name. At least one is required.                                                                                                                                                                                                   |
| `trustedProxies` | array of strings | no       | `[]`     | IP addresses and CIDR ranges of the reverse proxies in front of Ratatoskr. See [Reverse proxy](#reverse-proxy). Ranges must not have host bits set: use `10.0.0.0/8`, not `10.0.0.1/8`. IPv6 zones and IPv4-mapped IPv6 addresses are not allowed.               |
| `logLevel`       | string           | no       | `"info"` | Minimum level of the log messages: `debug`, `info`, `warn`, or `error`. Case does not matter.                                                                                                                                                                    |

### Rate limits

| Option             | Type     | Required | Description                                                                                    |
| ------------------ | -------- | -------- | ---------------------------------------------------------------------------------------------- |
| `perIpPerEndpoint` | integer  | yes      | Number of submissions allowed from one client to one endpoint in the window. Must be positive. |
| `window`           | duration | yes      | Length of the window. Must be positive.                                                        |

The window of a client starts at its first request. Every `POST` request from an
allowed origin counts, including those that are rejected later, for example
because of a missing member. A client is one IPv4 address or one IPv6 `/64`
network, as one visitor usually controls a whole `/64`. The counts are kept in
memory, so restarting resets them.

### SMTP

| Option        | Type     | Required | Default                           | Description                                                                                                                                                                                     |
| ------------- | -------- | -------- | --------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `host`        | string   | yes      |                                   | Hostname or IP address of the server, without a port. With TLS, the certificate of the server must be valid for it.                                                                             |
| `port`        | integer  | no       | 465 for `implicit`, otherwise 587 | Port of the server, from 1 to 65535.                                                                                                                                                            |
| `tlsMode`     | string   | no       | `"starttls"`                      | `starttls` encrypts the connection with STARTTLS and fails if the server does not support it. `implicit` uses TLS from the start. `none` does not encrypt, and cannot be used with credentials. |
| `username`    | string   | no       |                                   | Username for the server. Must be set together with one of the passwords.                                                                                                                        |
| `password`    | string   | no       |                                   | Password for the server. Cannot be combined with `passwordEnv`.                                                                                                                                 |
| `passwordEnv` | string   | no       |                                   | Name of an environment variable that contains the password. Starting fails if the variable is unset or empty.                                                                                   |
| `heloName`    | string   | no       | hostname of the machine           | Hostname that Ratatoskr introduces itself with. Set it to a full domain name if the server rejects the default.                                                                                 |
| `timeout`     | duration | no       | `"5s"`                            | Maximum time for sending one email, from connecting to the final reply. Must not be negative; `"0s"` means the default.                                                                         |

Prefer `passwordEnv` over `password`, so that the config file contains no
secrets. The server must support the `PLAIN` or the `LOGIN` authentication
mechanism and at least TLS 1.2. Neither starting Ratatoskr nor `ratatoskr check`
connects to the SMTP server, so send a test submission after changing these
options.

### Endpoints

Each endpoint is usually one form. The name of the endpoint is a part of its
URL: `contact` is at `/v1/submit/contact`. It must be usable in a URL path
without escaping, so prefer letters, digits, and hyphens.

| Option            | Type             | Required     | Default          | Description                                                                                                                                                        |
| ----------------- | ---------------- | ------------ | ---------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `token`           | string           | yes          |                  | Value that the website must send in the `X-Ratatoskr-Token` header. Printable ASCII without leading or trailing spaces.                                            |
| `allowedOrigins`  | array of strings | yes          |                  | Origins of the websites that may use the endpoint. See below. At least one is required.                                                                            |
| `from`            | string           | yes          |                  | Sender of the emails, as `info@example.com` or `Name <info@example.com>`. Use an address that your SMTP server allows you to send from, not the visitor's address. |
| `to`              | array of strings | yes          |                  | Recipients, in the same format. At least one is required. If the SMTP server rejects one of them, the email is not sent to anybody.                                |
| `replyToMember`   | string           | no           |                  | Name of the member that contains the visitor's email address. See [Reply-To](#reply-to).                                                                           |
| `subjectTemplate` | string           | yes          |                  | The [template](#templates) of the subject itself, not a path. Must not contain newlines.                                                                           |
| `textTemplate`    | string           | one of these |                  | Path to the [template](#templates) for the plain text version of the email.                                                                                        |
| `htmlTemplate`    | string           | one of these |                  | Path to the [template](#templates) for the HTML version. If both are set, the email contains both, and the recipient's email client chooses.                       |
| `members`         | object           | no           | `{}`             | The [members](#members-and-validation) of the JSON object that the website sends. Without any, only an empty object is accepted.                                   |
| `rateLimit`       | object           | no           | the global limit | [Rate limit](#rate-limits) for this endpoint. It replaces the global one, so both of its options are required.                                                     |
| `bodyMaxBytes`    | integer          | no           | the global limit | Maximum body size for this endpoint. Must be positive.                                                                                                             |

Relative template paths are relative to the directory of the config file, not to
the working directory.

An origin is a scheme, a host, and an optional port, such as
`https://example.com` or `http://localhost:3000`. It must not have a path, not
even a trailing slash. There are no wildcards, and `https://example.com` and
`https://www.example.com` are different origins, so list every one that visitors
can use. Write international domain names in the `xn--` form.

> [!WARNING]
> The token is not a secret. Everybody can read it in the JavaScript of the
> website, and it does not prove who is sending the form. Likewise, the origin
> check only binds browsers: any other program can send whatever `Origin` header
> it wants. Together with a honeypot and the rate limit, they reduce abuse but
> do not prevent it.

## Members and validation

`members` defines what a submission may contain. Each member has a name, and
these options:

| Option     | Type    | Required      | Default | Description                                                          |
| ---------- | ------- | ------------- | ------- | -------------------------------------------------------------------- |
| `type`     | string  | yes           |         | `string`, `bool`, `int`, or `objects`.                               |
| `required` | boolean | no            | `false` | Whether the visitor must fill in the member. See the next table.     |
| `honeypot` | boolean | no            | `false` | Whether the member is a [honeypot](#honeypots).                      |
| `members`  | object  | for `objects` |         | Members of each object in the list. Not allowed for the other types. |

| Type      | Accepted values                                       | With `required`                                       | Value in templates if missing |
| --------- | ----------------------------------------------------- | ----------------------------------------------------- | ----------------------------- |
| `string`  | A string.                                             | Must contain something else than whitespace.          | `""`                          |
| `bool`    | `true` or `false`.                                    | Must be `true`, which suits consent checkboxes.       | `false`                       |
| `int`     | A 64-bit integer. Not `1.0`, `1e2`, or `"1"`.         | Must be present. Zero and negative numbers are valid. | `0`                           |
| `objects` | An array of objects that follow the nested `members`. | Must have at least one object.                        | an empty list                 |

A submission with a member that is not in the config is rejected, as is one with
a duplicate member, a wrong type, or `null`. Names are case-sensitive. Leave out
optional members that have no value; empty strings and empty arrays are also
fine. Strings have no other checks, such as a maximum length, except for the
member used for Reply-To.

A list of items looks like this:

```json
"rentalItems": {
  "type": "objects",
  "members": {
    "count": { "type": "int", "required": true },
    "name": { "type": "string", "required": true }
  }
}
```

It accepts `"rentalItems": [{"count": 12, "name": "Chair"}]`. Nested members
cannot be honeypots or have the type `objects`.

### Honeypots

A honeypot is a field that visitors do not see but that simple bots fill in. If
it contains any text, Ratatoskr responds as if the submission had succeeded but
sends no email. The log has a message about it.

A honeypot must be a `string` and cannot be `required`. Hide the field with CSS,
and prevent browsers from filling it in for real visitors, as their submissions
would silently disappear:

```html
<div style="display: none">
  <label
    >Leave this empty <input name="website" autocomplete="off" tabindex="-1"
  /></label>
</div>
```

Honeypots are not available in templates.

### Reply-To

With `replyToMember`, replying to the email writes to the visitor. It must name
a `string` member that is not a honeypot. The value must then be a single plain
ASCII email address, such as `jane@example.org`, or the submission is rejected.
If the member is optional and empty, the email has no Reply-To address.

## Templates

The subject, text, and HTML templates use the syntax of Go's
[`text/template`](https://pkg.go.dev/text/template) package. Members are
available by their names:

```
Name: {{.name}}
{{- if .phone}}
Phone: {{.phone}}
{{- end}}
{{- if .rentalItems}}

Rental items:
{{- range .rentalItems}}
{{.count}} x {{.name}}
{{- end}}
{{- end}}
```

- Optional members always exist, but they are empty if the visitor did not send
  them. Use `if` to leave out their labels.
- Lists are used with `range`. Inside it, `.name` is the member of the item. Use
  `$.name` for the member of the submission.
- Names that are not valid identifiers, such as `accept-terms`, need `index`:
  `{{if index . "accept-terms"}}Accepted{{end}}`. Prefer names such as
  `acceptTerms`.
- `{{-` and `-}}` remove the whitespace and the newlines next to them.
- `{{- /* text */ -}}` is a comment. It does not end up in the email.

### Subject

Every sequence of whitespace in the subject becomes one space. A submission is
rejected if the subject would contain a newline or be longer than 900 bytes.

### HTML

HTML templates use [`html/template`](https://pkg.go.dev/html/template), which
has the same syntax but escapes the values, so visitors cannot add their own
HTML to the emails. Nothing is escaped in text templates and subjects, as they
do not need it.

HTML shows line breaks as spaces. To keep the ones that the visitor wrote, put
the value in a `pre` element:

```html
<pre style="margin: 0; font-family: Arial, sans-serif; white-space: pre-wrap;">
{{.message}}</pre>
```

The CSS property would be enough in browsers, but some email clients do not
support it.

### Startup check

When Ratatoskr starts, it renders the templates with sample submissions: with
all members, with only the required ones, and with each optional member added or
left out. It does not start if one of these fails, for example because of a
syntax error or a misspelled `{{.nmae}}`. [`ratatoskr check`](#command-line)
does the same without starting the server. Neither can find:

- Misspelled names in `index`, which does not fail if there is no such member. A
  text template shows `<no value>`, and an HTML template shows nothing.
- Mistakes in parts that depend on a certain value or on a certain combination
  of optional members. For example, the samples never reach the inside of
  `{{if eq .topic "sales"}}`. If such a part fails with a real submission, the
  visitor gets the status 500, and no email is sent.
- Mistakes in the wording and the layout.

Always send a test submission after changing a template.

## HTTP API

This section is for the developers of the websites.

### Request

```
POST /v1/submit/<endpoint>
```

| Header              | Value                                                                                  |
| ------------------- | -------------------------------------------------------------------------------------- |
| `Content-Type`      | `application/json`                                                                     |
| `X-Ratatoskr-Token` | The `token` of the endpoint.                                                           |
| `Origin`            | One of the `allowedOrigins`. Browsers set this themselves. Other programs must add it. |

The body is a JSON object in UTF-8 with the [members](#members-and-validation)
of the endpoint. An ordinary HTML form without JavaScript does not work, as it
can send neither JSON nor the token.

```js
const form = document.querySelector("#contact-form");
const message = document.querySelector("#contact-form-message");

form.addEventListener("submit", async (event) => {
  event.preventDefault();

  const data = new FormData(form);
  let status = 0;

  try {
    const response = await fetch(
      "https://forms.example.com/v1/submit/contact",
      {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "X-Ratatoskr-Token": "change-me",
        },
        body: JSON.stringify({
          name: data.get("name"),
          email: data.get("email"),
          message: data.get("message"),
          consent: data.has("consent"), // checkbox
          website: data.get("website"), // honeypot
        }),
      },
    );
    status = response.status;
  } catch {
    // The network failed, or the browser did not let us read the response.
  }

  if (status === 205) {
    form.reset();
    message.textContent = "Thank you! Your message has been sent.";
  } else if (status === 400) {
    message.textContent = "Please check the form and try again.";
  } else if (status === 429) {
    message.textContent = "Too many messages. Please try again later.";
  } else {
    message.textContent = "Sending failed. Please try again later or call us.";
  }
});
```

Values from form fields are strings. Convert them for `int` members, for example
with `Number(data.get("count"))`. Disable the submit button while waiting, so
that an impatient visitor does not send the form twice.

### Response

Success is `205 Reset Content` **without a body**, so do not call
`response.json()`. Clear the form only when you get this status, as otherwise
the visitor loses what they wrote. The errors have a short text in English that
only repeats the name of the status.

| Status | Meaning                                                                                       | What the website should do                                                                      |
| ------ | --------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------- |
| 205    | The SMTP server accepted the email, or the submission was discarded because of a honeypot.    | Clear the form and thank the visitor.                                                           |
| 400    | The body is not valid JSON, or the members do not match the config. The log tells the reason. | Validate the form before sending it. Ask the visitor to check it, especially the email address. |
| 401    | The token is missing or wrong.                                                                | Fix the token on the website.                                                                   |
| 403    | The `Origin` header is missing or not in `allowedOrigins`.                                    | Fix `allowedOrigins`.                                                                           |
| 404    | There is no such endpoint.                                                                    | Fix the URL.                                                                                    |
| 405    | The method is not `POST` or `OPTIONS`.                                                        | Fix the method.                                                                                 |
| 408    | Receiving the body took too long.                                                             | Ask the visitor to try again.                                                                   |
| 413    | The body is larger than `bodyMaxBytes`.                                                       | Ask the visitor to shorten the message.                                                         |
| 415    | The content type is not `application/json`.                                                   | Fix the header.                                                                                 |
| 429    | The client reached the rate limit. `Retry-After` has the seconds until it resets.             | Ask the visitor to try again later.                                                             |
| 500    | Something unexpected failed, such as a template. The log tells the reason.                    | Say that sending failed, and give another way to make contact.                                  |
| 502    | The email could not be given to the SMTP server.                                              | Same as for 500. See the note below.                                                            |

> [!IMPORTANT]
> There are no automatic retries and no queue. If the SMTP server cannot be
> reached, the visitor gets an error, and the submission is lost unless they
> send it again. After a 502, the email may in rare cases have been sent anyway:
> the SMTP server can accept a message although its reply gets lost. Trying
> again can then produce a duplicate.

### CORS

Ratatoskr handles CORS for the origins in `allowedOrigins`. As the request has a
JSON body and a custom header, the browser first sends an `OPTIONS` request,
which gets the status 204 and does not count toward the rate limit. If the
website has a Content Security Policy, its `connect-src` must allow the server.

Some responses have no CORS headers, so `fetch` fails with a `TypeError` instead
of returning them. This happens if the origin is not allowed (403), if the
endpoint does not exist (404), and with the errors that a reverse proxy creates
itself. The developer tools of the browser and the logs show the actual reason.

`Retry-After` and `X-Request-ID` are not readable from JavaScript on another
origin, as Ratatoskr does not expose them. They are visible in the developer
tools and to other programs.

## Running in production

Ratatoskr speaks plain HTTP. Put it behind a reverse proxy that handles HTTPS,
and let it listen only on an address that the proxy uses, such as
`127.0.0.1:8080`. Browsers do not let a website on HTTPS send forms to a server
without it.

### systemd

[`examples/ratatoskr.service`](examples/ratatoskr.service) runs the program as
its own unprivileged user with access to little else than the network and its
files. Create the user and a directory for the files:

```sh
sudo useradd --system --user-group --no-create-home --shell /usr/sbin/nologin ratatoskr
sudo install -d -m 750 -o root -g ratatoskr /etc/ratatoskr
```

Put the config in `/etc/ratatoskr/config.json` and the templates next to it. The
user `ratatoskr` must be able to read them. Create a file for the SMTP password
that only root can read:

```sh
sudo install -m 600 /dev/null /etc/ratatoskr/ratatoskr.env
sudoedit /etc/ratatoskr/ratatoskr.env
```

It has one line, with the variable that the config names in `passwordEnv`:

```sh
SMTP_PASSWORD='the password'
```

Then copy the unit to `/etc/systemd/system/ratatoskr.service` and start it:

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now ratatoskr
```

After changing the config, the templates, or the password, check them before
restarting. The check needs the variable from `passwordEnv` like the service
does. This runs it as the same user and lets systemd read the variable from the
file, so the password is not on the command line:

```sh
sudo systemd-run --quiet --collect --pipe --wait \
  --property=User=ratatoskr --property=Group=ratatoskr \
  --property=EnvironmentFile=/etc/ratatoskr/ratatoskr.env \
  /usr/local/bin/ratatoskr check -config /etc/ratatoskr/config.json
```

If it succeeds, restart the service:

```sh
sudo systemctl restart ratatoskr
```

To test a new config before replacing the one in use, give the check its path
instead. Relative template paths are relative to the new file.

The unit does not run the check in `ExecStartPre=`, as that would not help:
systemd stops the running service before it, so a failure would still leave the
service stopped.

### Reverse proxy

[`examples/nginx.conf`](examples/nginx.conf) is a server block for nginx. With
any proxy, take care of these:

- **Set `X-Real-IP` to the address of the visitor, and overwrite the value that
  the client sent.** If the proxy passes the client's own header on, anybody can
  avoid the rate limit. `X-Forwarded-For` is not used. If there is another proxy
  or a CDN in front of yours, configure your proxy to find the address of the
  visitor first.
- **Add the address of the proxy to `trustedProxies`.** This is the address that
  Ratatoskr sees the connections coming from, such as `127.0.0.1`. The header is
  ignored from all other addresses. Without this, all visitors behind the proxy
  look like one client and share one rate limit. Do not add addresses that
  visitors can connect from directly.
- **Allow bodies larger than `bodyMaxBytes`**, so that the website gets the 413
  from Ratatoskr, which has the CORS headers.
- **Use a longer read timeout than Ratatoskr.** See the next section.

If a trusted proxy sends no valid `X-Real-IP`, Ratatoskr logs a warning and uses
the address of the proxy.

### Timeouts

| What                                                   | Time                  |
| ------------------------------------------------------ | --------------------- |
| Receiving the headers of a request                     | 5 s                   |
| Receiving the whole request                            | 10 s                  |
| Sending the email                                      | `smtp.timeout`        |
| From the end of the headers to the end of the response | 15 s + `smtp.timeout` |
| Finishing the requests in progress when stopping       | 15 s + `smtp.timeout` |
| Keeping an idle connection open                        | 2 min                 |

Both the read timeout of the proxy (`proxy_read_timeout` in nginx) and the stop
timeout of the service manager (`TimeoutStopSec` in systemd) must be longer than
15 seconds plus `smtp.timeout`. That is 20 seconds with the default of `"5s"`
and 25 seconds in the example config, so the example files use 30 seconds. With
a shorter timeout in the proxy, visitors can get an error although the email is
sent. With a shorter one in the service manager, a restart can lose submissions.

Ratatoskr stops on `SIGTERM` and `SIGINT`. It stops accepting connections
immediately and finishes the requests in progress, even if the visitor has
closed the page.

### Health check

`GET /health` returns the status 200 with an empty body when the server is
running. It does not check that the SMTP server works. The proxy does not need
to make it public. Successful checks are logged only with the log level `debug`,
so that monitoring does not fill the logs.

```sh
curl -fsS http://127.0.0.1:8080/health
```

### Logs

The logs are lines of `key=value` pairs on the standard output. Errors in the
config file and on the command line are on the standard error instead. With
systemd, both are in the journal:

```sh
journalctl -u ratatoskr
```

Each request has a `request handled` line with the method, path, status,
duration, and **IP address of the client**, and each submission whose body is
read and checked also has a line about its outcome. Requests rejected before
that, for example because of the origin, the token, or the rate limit, only have
the first line. The lines of one request have the same `requestId`, which is
also in the `X-Request-ID` header of the response. The level is `info`, or
`error` if sending failed. The exceptions are successful `GET` and `HEAD`
requests to `/health`, which have the level `debug`.

Submitted values and tokens are never logged. A rejected submission is logged
with the name of the member and the problem, and a failed email with the stage
and the reply code of the SMTP server. The message can include a recipient
address from your config.

## Examples

Copy these from [`examples`](examples) and edit them. The tests of Ratatoskr
cover the config and the templates.

| File                                              | Description                                                                                               |
| ------------------------------------------------- | --------------------------------------------------------------------------------------------------------- |
| [`config.json`](examples/config.json)             | Two endpoints: `contact` is a contact form, and `rental` is the same with an optional list of items.      |
| [`templates/en`](examples/templates/en)           | Text and HTML templates for both in English.                                                              |
| [`templates/fi`](examples/templates/fi)           | The same in Finnish. Change the template paths, and use the subject `Uusi yhteydenottopyyntö: {{.name}}`. |
| [`ratatoskr.service`](examples/ratatoskr.service) | systemd unit.                                                                                             |
| [`nginx.conf`](examples/nginx.conf)               | nginx server block.                                                                                       |

Replace the tokens in the config with your own, for example from
`openssl rand -hex 16`.

## License

Ratatoskr is licensed under the [Apache License 2.0](LICENSE).
