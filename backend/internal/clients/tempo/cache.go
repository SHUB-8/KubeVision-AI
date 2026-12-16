package tempo

import (
	"time"

	"github.com/kubevision/backend/models"
)

type cachedTrace struct {
	spans     []models.Span
	expiresAt time.Time
}

func (c *Client) cachedTrace(traceID string) ([]models.Span, bool) {
	now := time.Now()
	c.traceCacheMu.RLock()
	entry, ok := c.traceCache[traceID]
	c.traceCacheMu.RUnlock()
	if !ok {
		return nil, false
	}
	if !now.Before(entry.expiresAt) {
		c.traceCacheMu.Lock()
		if cur, exists := c.traceCache[traceID]; exists && !now.Before(cur.expiresAt) {
			delete(c.traceCache, traceID)
		}
		c.traceCacheMu.Unlock()
		return nil, false
	}
	return cloneSpans(entry.spans), true
}

func (c *Client) cacheTrace(traceID string, spans []models.Span) {
	// Clone outside the cache lock so concurrent readers/workers are never blocked.
	copied := cloneSpans(spans)
	now := time.Now()
	c.traceCacheMu.Lock()
	defer c.traceCacheMu.Unlock()
	if c.traceCache == nil {
		c.traceCache = make(map[string]cachedTrace)
	}

	for id, entry := range c.traceCache {
		if !now.Before(entry.expiresAt) {
			delete(c.traceCache, id)
		}
	}
	if _, exists := c.traceCache[traceID]; !exists && len(c.traceCache) >= maxTraceCacheEntries {
		var oldestID string
		var oldestExpiry time.Time
		for id, entry := range c.traceCache {
			if oldestID == "" || entry.expiresAt.Before(oldestExpiry) {
				oldestID = id
				oldestExpiry = entry.expiresAt
			}
		}
		delete(c.traceCache, oldestID)
	}
	c.traceCache[traceID] = cachedTrace{
		spans:     copied,
		expiresAt: now.Add(traceCacheTTL),
	}
}

func cloneSpans(spans []models.Span) []models.Span {
	cloned := make([]models.Span, len(spans))
	for i, span := range spans {
		cloned[i] = span
		if span.Attributes != nil {
			cloned[i].Attributes = make(map[string]string, len(span.Attributes))
			for key, value := range span.Attributes {
				cloned[i].Attributes[key] = value
			}
		}
	}
	return cloned
}
