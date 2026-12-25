// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package submission

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/anttikivi/ratatoskr/internal/config"
	"github.com/anttikivi/ratatoskr/internal/server"
)

// errHoneypot is returned for otherwise readable payloads that have a value in
// a honeypot member.
var errHoneypot = errors.New("honeypot member is not empty")

// decodePayload validates the request body and returns the values of all
// members except honeypots. The values of missing optional members are zero
// values. The types of the values are string, bool, int, and []map[string]any.
//
// The returned errors do not contain anything from the body, not even the names
// of unknown members, as they are chosen by the client.
func decodePayload(members map[string]config.EndpointMember, body []byte) (map[string]any, error) {
	payload, err := decodeObject(body)
	if err != nil {
		return nil, err
	}

	// Check the honeypots first so that the result does not depend on the other
	// mistakes that a bot has made.
	for name, value := range payload {
		if !members[name].Honeypot || value.Kind() != jsontext.KindString {
			continue
		}

		var text string

		err = json.Unmarshal(value, &text)
		if err != nil || text != "" {
			return nil, errHoneypot
		}
	}

	return decodeMembers("", members, payload)
}

// decodeObject splits a JSON object into its members. It also checks the syntax
// of the values, including that they have no duplicate names.
func decodeObject(data jsontext.Value) (map[string]jsontext.Value, error) {
	if data.Kind() != jsontext.KindBeginObject {
		return nil, fmt.Errorf("%w: expected a JSON object", server.ErrInvalidPayload)
	}

	var object map[string]jsontext.Value

	err := json.Unmarshal(data, &object)
	if err == nil {
		return object, nil
	}

	problem := "malformed JSON"
	if errors.Is(err, jsontext.ErrDuplicateName) {
		problem = "duplicate member name"
	}

	syntaxErr, ok := errors.AsType[*jsontext.SyntacticError](err)
	if ok {
		problem = fmt.Sprintf("%s after byte %d", problem, syntaxErr.ByteOffset)
	}

	return nil, fmt.Errorf("%w: %s", server.ErrInvalidPayload, problem)
}

// decodeMembers validates the members of an object. The path is the location of
// the object in the payload, and it is empty for the payload itself.
func decodeMembers(
	path string,
	members map[string]config.EndpointMember,
	object map[string]jsontext.Value,
) (map[string]any, error) {
	for name := range object {
		_, ok := members[name]
		if ok {
			continue
		}

		if path == "" {
			return nil, fmt.Errorf("%w: unknown member", server.ErrInvalidPayload)
		}

		return nil, memberError(path, "has an unknown member")
	}

	values := make(map[string]any, len(members))

	for _, name := range slices.Sorted(maps.Keys(members)) {
		member := members[name]

		memberPath := joinPath(path, name)

		data, ok := object[name]
		if !ok {
			if member.Required {
				return nil, memberError(memberPath, "is required")
			}

			if !member.Honeypot {
				values[name] = zeroValue(member.Type)
			}

			continue
		}

		value, err := decodeValue(memberPath, &member, data)
		if err != nil {
			return nil, err
		}

		if !member.Honeypot {
			values[name] = value
		}
	}

	return values, nil
}

// decodeValue validates the value of a member. The decoder would accept null
// for all types, so the kind of the value must be checked first.
func decodeValue(path string, member *config.EndpointMember, data jsontext.Value) (any, error) {
	kind := data.Kind()

	switch member.Type {
	case config.MemberTypeString:
		var value string

		if kind != jsontext.KindString || json.Unmarshal(data, &value) != nil {
			return nil, memberError(path, "must be a string")
		}

		if member.Required && strings.TrimSpace(value) == "" {
			return nil, memberError(path, "is required but empty")
		}

		return value, nil
	case config.MemberTypeBool:
		if kind != jsontext.KindTrue && kind != jsontext.KindFalse {
			return nil, memberError(path, "must be a boolean")
		}

		if member.Required && kind != jsontext.KindTrue {
			return nil, memberError(path, "is required but false")
		}

		return kind == jsontext.KindTrue, nil
	case config.MemberTypeInt:
		var value int

		if kind != jsontext.KindNumber || json.Unmarshal(data, &value) != nil {
			return nil, memberError(path, "must be an integer")
		}

		return value, nil
	case config.MemberTypeObjects:
		return decodeObjects(path, member, data)
	default:
		return nil, fmt.Errorf("%w %q of member %q", errMemberType, member.Type, path)
	}
}

func decodeObjects(path string, member *config.EndpointMember, data jsontext.Value) ([]map[string]any, error) {
	var items []jsontext.Value

	if data.Kind() != jsontext.KindBeginArray || json.Unmarshal(data, &items) != nil {
		return nil, memberError(path, "must be an array of objects")
	}

	if member.Required && len(items) == 0 {
		return nil, memberError(path, "is required but empty")
	}

	values := make([]map[string]any, 0, len(items))

	for i, item := range items {
		itemPath := fmt.Sprintf("%s[%d]", path, i)

		if item.Kind() != jsontext.KindBeginObject {
			return nil, memberError(itemPath, "must be an object")
		}

		object, err := decodeObject(item)
		if err != nil {
			return nil, err
		}

		value, err := decodeMembers(itemPath, member.Members, object)
		if err != nil {
			return nil, err
		}

		values = append(values, value)
	}

	return values, nil
}

// zeroValue returns the value for a missing optional member.
func zeroValue(memberType config.MemberType) any {
	switch memberType {
	case config.MemberTypeBool:
		return false
	case config.MemberTypeInt:
		return 0
	case config.MemberTypeObjects:
		return []map[string]any{}
	case config.MemberTypeString:
		return ""
	default:
		return nil
	}
}

// joinPath returns the path of a member of the object at the given path.
func joinPath(path, name string) string {
	if path == "" {
		return name
	}

	return path + "." + name
}

func memberError(path, problem string) error {
	return fmt.Errorf("%w: member %q %s", server.ErrInvalidPayload, path, problem)
}
