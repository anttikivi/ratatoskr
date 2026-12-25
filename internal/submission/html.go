// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package submission

import (
	"fmt"
	"html/template"
)

// parseHTML is in its own file because the packages for HTML and text templates
// have the same name.
func parseHTML(content string) (*template.Template, error) {
	parsed, err := template.New("html").Option(missingKey).Parse(content)
	if err != nil {
		return nil, fmt.Errorf("invalid HTML template: %w", err)
	}

	return parsed, nil
}
