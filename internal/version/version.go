// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

// Package version provides build and version information of the current binary.
package version

// Version is the parsed version object of the current build. It is created in
// [init].
//
// TODO: Use an actual parsed version.
var Version string //nolint:gochecknoglobals // version must be global

// Build information populated at build time.
//
//nolint:gochecknoglobals // build information must be global
var (
	BuildVersion string
	Revision     string
)

func init() { //nolint:gochecknoinits // version must be populated when the module is first used
	Version = BuildVersion
}
