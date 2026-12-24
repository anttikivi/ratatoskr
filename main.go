// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

/*
 * Ratatoskr is a request-to-action backend for static websites for sending data
 * as emails via SMTP.
 */
package main

import (
	"flag"
	"fmt"
	"log"
	"os"

	"github.com/anttikivi/ratatoskr/internal/config"
	"github.com/anttikivi/ratatoskr/internal/version"
)

func main() {
	if len(os.Args) > 1 {
		if os.Args[1] == "version" {
			_, err := fmt.Fprintf(os.Stdout, "ratatoskr version %s\n", version.Version)
			if err != nil {
				log.Fatal(err)
			}

			return
		}
	}

	cfgFlag := flag.String("config", "/etc/ratatoskr.json", "path to the config file")
	httpAddress := flag.String("http-address", "", "listen to HTTP on the given address")

	flag.Parse()

	_, err := config.Load(*cfgFlag)
	if err != nil {
		log.Fatal(err)
	}

	_ = httpAddress
}
