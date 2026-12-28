package main

import (
	"sync"
	"time"
)

type cacheEntry[T any] struct {
	value T
	exp   time.Time
}

type Cache[T any] struct {
	mu sync.Mutex
	m  map[string]cacheEntry[T]
}

func newCache[T any]() *Cache[T] {
	return &Cache[T]{m: map[string]cacheEntry[T]{}}
}

func (c *Cache[T]) Get(key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.m[key]
	if !ok {
		var zero T
		return zero, false
	}
	if !entry.exp.IsZero() && time.Now().After(entry.exp) {
		delete(c.m, key)
		var zero T
		return zero, false
	}
	return entry.value, true
}

func (c *Cache[T]) Set(key string, value T, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}
	c.m[key] = cacheEntry[T]{value: value, exp: exp}
	if len(c.m) > 300 {
		now := time.Now()
		for k, v := range c.m {
			if !v.exp.IsZero() && now.After(v.exp) {
				delete(c.m, k)
			}
		}
		for len(c.m) > 300 {
			for k := range c.m {
				delete(c.m, k)
				break
			}
		}
	}
}
