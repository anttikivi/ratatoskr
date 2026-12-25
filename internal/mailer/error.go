// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package mailer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"os"
)

// The stages of sending an email in the order in which they happen.
const (
	stageConnect stage = iota
	stageTLS
	stageGreeting
	stageHello
	stageSTARTTLS
	stageAuth
	stageMail
	stageRcpt
	stageData
	stageContent
	stageReply
)

// DeliveryError is the error for an email that the SMTP server did not accept.
// It does not wrap the original error or include the text of the server's
// reply, as they can quote the message or the credentials.
type DeliveryError struct {
	detail    string
	recipient string
	stage     stage
	code      int
}

type stage int

// newDeliveryError describes an error from the SMTP client.
func newDeliveryError(ctx context.Context, failed stage, err error) *DeliveryError {
	deliveryErr := &DeliveryError{detail: "", recipient: "", stage: failed, code: 0}

	reply, ok := errors.AsType[*textproto.Error](err)
	if ok {
		deliveryErr.code = reply.Code
		deliveryErr.detail = fmt.Sprintf("the server replied with %d", reply.Code)

		return deliveryErr
	}

	deliveryErr.detail = describeError(ctx, failed, err)

	if failed == stageReply {
		deliveryErr.detail += ", the server may still have accepted the message"
	}

	return deliveryErr
}

// describeError describes an error other than a reply from the server.
func describeError(ctx context.Context, failed stage, err error) string {
	if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "timed out"
	}

	if ctx.Err() != nil {
		return "canceled"
	}

	// Nothing confidential has been sent to the server yet, so the error cannot
	// contain anything that the server has repeated.
	if failed < stageAuth || errors.Is(err, errAuthMechanism) {
		return err.Error()
	}

	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "the server closed the connection"
	}

	opErr, ok := errors.AsType[*net.OpError](err)
	if ok {
		return opErr.Error()
	}

	return fmt.Sprintf("unexpected error of type %T", err)
}

// Code returns the reply code from the SMTP server, or zero if the failure was
// not caused by a reply.
func (e *DeliveryError) Code() int {
	return e.code
}

// Error implements error.
func (e *DeliveryError) Error() string {
	if e.recipient != "" {
		return fmt.Sprintf("SMTP failure during %s for %s: %s", e.stage, e.recipient, e.detail)
	}

	return fmt.Sprintf("SMTP failure during %s: %s", e.stage, e.detail)
}

// String implements fmt.Stringer.
func (s stage) String() string {
	switch s {
	case stageConnect:
		return "connecting"
	case stageTLS:
		return "TLS handshake"
	case stageGreeting:
		return "greeting"
	case stageHello:
		return "EHLO"
	case stageSTARTTLS:
		return "STARTTLS"
	case stageAuth:
		return "authentication"
	case stageMail:
		return "MAIL FROM"
	case stageRcpt:
		return "RCPT TO"
	case stageData:
		return "DATA"
	case stageContent:
		return "sending the message"
	case stageReply:
		return "waiting for the final reply"
	default:
		return "an unknown stage"
	}
}
