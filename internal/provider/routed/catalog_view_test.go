package routed

import (
	"maps"
	"time"

	apimodels "github.com/jack-work/figaro/api/models"
)

func (c *catalogCache) fetchedAt() time.Time   { return c.current().fetched }
func (c *catalogCache) validatedAt() time.Time { return c.current().validated }

func (c *catalogCache) markFetched(at time.Time) {
	v := c.current()
	if err := c.apply(v, newCatalogWrite().put(keyFetched, nanos(at))); err != nil {
		panic(err)
	}
}

func (c *catalogCache) put(id string, e apimodels.Entry) {
	v := c.current()
	entries := maps.Clone(v.entries)
	entries[id] = e
	w := newCatalogWrite()
	w.hold(c, keyListing, &catalogListing{entries: entries, listed: v.listed, authorized: v.authorized})
	if err := c.apply(v, w); err != nil {
		panic(err)
	}
}
