// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"maps"
	"net/netip"
	"sync"
	"time"
)

// ipv6ClientBits is the length of the IPv6 prefix that identifies a client. A
// single client usually controls a whole /64 network and could otherwise avoid
// the limit by changing its address.
const ipv6ClientBits = 64

// rateLimiter is a fixed window rate limiter for the clients of one endpoint. A
// client is a single IPv4 address or an IPv6 /64 network.
type rateLimiter struct {
	nextSweep time.Time
	// buckets has the clients as the keys, as returned by clientKey.
	buckets map[netip.Addr]bucket
	window  time.Duration
	limit   int
	mu      sync.Mutex
}

// bucket counts the requests from one client in its current window.
type bucket struct {
	resetAt time.Time
	count   int
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{
		nextSweep: time.Now().Add(window),
		buckets:   make(map[netip.Addr]bucket),
		window:    window,
		limit:     limit,
		mu:        sync.Mutex{},
	}
}

// allow counts a request from the client with the given address and reports
// whether it is within the limit. If it is not, allow also returns the time
// until the limit resets.
func (l *rateLimiter) allow(addr netip.Addr) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()

	// Sweeping at most once per window keeps the cost of a request low on
	// average and still bounds the map to the clients seen in the last two
	// windows.
	if !now.Before(l.nextSweep) {
		maps.DeleteFunc(l.buckets, func(_ netip.Addr, b bucket) bool {
			return !now.Before(b.resetAt)
		})

		l.nextSweep = now.Add(l.window)
	}

	key := clientKey(addr)

	current, ok := l.buckets[key]
	if !ok || !now.Before(current.resetAt) {
		current = bucket{resetAt: now.Add(l.window), count: 0}
	}

	if current.count >= l.limit {
		return current.resetAt.Sub(now), false
	}

	current.count++
	l.buckets[key] = current

	return 0, true
}

// clientKey returns the address that all addresses of the same client share.
func clientKey(addr netip.Addr) netip.Addr {
	addr = addr.Unmap()
	if !addr.Is6() {
		return addr
	}

	return netip.PrefixFrom(addr, ipv6ClientBits).Masked().Addr()
}
