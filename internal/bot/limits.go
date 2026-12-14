package bot

import (
	"sync"
	"time"
)

// Limits are the per-chat limits against misuse (PLAN.md §8.3). Nobody should be able to use the
// bot to hammer a city's website, and a chat stuck in a loop must not flood the database.
// They are counted in memory: a restart gives everybody a fresh start, which is fine for this purpose.
type Limits struct {
	SetupsPerDay     int // finished setups and address changes
	AddressesPerHour int // typed addresses (street searches)
	LookupsPerHour   int // requests to a city website while a person waits
}

// DefaultLimits are the numbers from PLAN.md §8.3.
var DefaultLimits = Limits{SetupsPerDay: 5, AddressesPerHour: 30, LookupsPerHour: 20}

func (l Limits) withDefaults() Limits {
	if l.SetupsPerDay <= 0 {
		l.SetupsPerDay = DefaultLimits.SetupsPerDay
	}
	if l.AddressesPerHour <= 0 {
		l.AddressesPerHour = DefaultLimits.AddressesPerHour
	}
	if l.LookupsPerHour <= 0 {
		l.LookupsPerHour = DefaultLimits.LookupsPerHour
	}
	return l
}

// counter counts events per key inside a sliding window.
type counter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

func newCounter() *counter { return &counter{hits: map[string][]time.Time{}} }

// used is how many events of this key happened inside the window.
func (c *counter) used(key string, window time.Duration, now time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.prune(key, window, now))
}

// take records one event if fewer than max happened inside the window. It reports whether it did.
func (c *counter) take(key string, max int, window time.Duration, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.prune(key, window, now)
	if len(h) >= max {
		return false
	}
	c.hits[key] = append(h, now)
	return true
}

// record adds an event without checking (the limit is checked elsewhere).
func (c *counter) record(key string, window time.Duration, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hits[key] = append(c.prune(key, window, now), now)
}

func (c *counter) prune(key string, window time.Duration, now time.Time) []time.Time {
	h := c.hits[key]
	cut := now.Add(-window)
	i := 0
	for i < len(h) && !h[i].After(cut) {
		i++
	}
	h = h[i:]
	if len(h) == 0 {
		delete(c.hits, key) // forget chats that stopped, so the map does not grow forever
		return nil
	}
	c.hits[key] = h
	return h
}
