package archive

import (
	"testing"
)

// SetAfterUpload sets the crash hook of the service (tests only).
func SetAfterUpload(s *Service, f func() error) { s.afterUpload = f }

func TestSegmentCacheLimit(t *testing.T) {
	c := newSegmentCache(100)
	seg := func(cost int64) *decodedSegment { return &decodedSegment{cost: cost} }
	c.put(1, seg(40))
	c.put(2, seg(40))
	if _, ok := c.get(1); !ok { // 1 is now the most recently used
		t.Fatal("1 missing")
	}
	c.put(3, seg(40)) // over the limit: 2 is the oldest and goes
	if _, ok := c.get(2); ok {
		t.Error("2 should be evicted")
	}
	if _, ok := c.get(1); !ok {
		t.Error("1 should stay")
	}
	if _, ok := c.get(3); !ok {
		t.Error("3 should be there")
	}
	if c.used != 80 {
		t.Errorf("used = %d, want 80", c.used)
	}
	c.put(4, seg(500)) // never fits
	if _, ok := c.get(4); ok || c.used != 80 {
		t.Error("an oversized segment was cached")
	}
	c.remove(1)
	if c.used != 40 || c.ll.Len() != 1 {
		t.Errorf("after remove: used = %d, len = %d", c.used, c.ll.Len())
	}
}
