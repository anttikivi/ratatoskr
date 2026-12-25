// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package server //nolint:testpackage // exercise the limiter directly

import (
	"net/netip"
	"testing"
	"testing/synctest"
	"time"
)

func TestRateLimiterWindow(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		limiter := newRateLimiter(2, time.Minute)
		addr := netip.MustParseAddr("192.0.2.1")

		for range 2 {
			_, ok := limiter.allow(addr)
			if !ok {
				t.Fatal("rejected a request within the limit")
			}
		}

		time.Sleep(20 * time.Second)

		retryAfter, ok := limiter.allow(addr)
		if ok || retryAfter != 40*time.Second {
			t.Errorf("got %v, %v for a request over the limit", retryAfter, ok)
		}

		_, ok = limiter.allow(netip.MustParseAddr("192.0.2.2"))
		if !ok {
			t.Error("the limit of one address affected another")
		}

		// The rejected request must not have extended the window.
		time.Sleep(retryAfter)

		_, ok = limiter.allow(addr)
		if !ok {
			t.Error("rejected a request in a new window")
		}
	})
}

func TestRateLimiterCountsIPv6PerNetwork(t *testing.T) {
	t.Parallel()

	limiter := newRateLimiter(1, time.Hour)

	for _, test := range []struct {
		addr string
		ok   bool
	}{
		{"2001:db8:0:1::1", true},
		{"2001:db8:0:1::2", false},
		{"2001:db8:0:1:ffff:ffff:ffff:ffff", false},
		{"2001:db8:0:2::1", true},
		{"2001:db8:0:0:ffff:ffff:ffff:ffff", true},
		// IPv4-mapped addresses are separate clients despite sharing a /64.
		{"::ffff:192.0.2.1", true},
		{"::ffff:192.0.2.2", true},
		{"192.0.2.1", false},
	} {
		_, ok := limiter.allow(netip.MustParseAddr(test.addr))
		if ok != test.ok {
			t.Errorf("expected %v for %s, got %v", test.ok, test.addr, ok)
		}
	}
}

func TestRateLimiterRemovesExpiredEntries(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		limiter := newRateLimiter(1, time.Minute)
		addr := netip.MustParseAddr("192.0.2.0")

		for range 100 {
			addr = addr.Next()
			limiter.allow(addr)
		}

		time.Sleep(30 * time.Second)

		recent := addr.Next()
		limiter.allow(recent)

		if len(limiter.buckets) != 101 {
			t.Fatalf("expected 101 entries before expiry, got %d", len(limiter.buckets))
		}

		time.Sleep(30 * time.Second)

		// This request triggers the sweep and is rejected, so it adds no entry.
		_, ok := limiter.allow(recent)
		if ok {
			t.Error("the sweep reset an address whose window had not expired")
		}

		if len(limiter.buckets) != 1 {
			t.Errorf("expected 1 entry after expiry, got %d", len(limiter.buckets))
		}
	})
}
