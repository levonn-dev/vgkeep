package cache_test

import (
	"context"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/levonn-dev/vgkeep/libs/go/valkeykit"
	"github.com/levonn-dev/vgkeep/libs/go/valkeytest"
	"github.com/levonn-dev/vgkeep/services/bff/internal/cache"
)

func newTestCache(t *testing.T) *cache.Cache {
	t.Helper()
	c, _ := newTestCacheWithClient(t)
	return c
}

// newTestCacheWithClient also returns the raw client for direct key access.
// Uses FlushDB, never FlushAll: this binary's database is scoped on the shared server.
func newTestCacheWithClient(t *testing.T) (*cache.Cache, *redis.Client) {
	t.Helper()
	ctx := context.Background()
	client, err := valkeykit.Connect(ctx, valkeytest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.FlushDB(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	return cache.New(client), client
}

func TestDenylist(t *testing.T) {
	c := newTestCache(t)
	ctx := context.Background()

	hit, err := c.DenylistHas(ctx, "jti-1")
	if err != nil || hit {
		t.Fatalf("empty denylist: hit=%v err=%v", hit, err)
	}
	if err := c.DenylistAdd(ctx, []string{"jti-1", "jti-2"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	for _, jti := range []string{"jti-1", "jti-2"} {
		if hit, _ := c.DenylistHas(ctx, jti); !hit {
			t.Fatalf("%s should be denylisted", jti)
		}
	}
	if err := c.DenylistAdd(ctx, nil, time.Minute); err != nil {
		t.Fatal("empty add must be a no-op, not an error")
	}
}

func TestRefreshLock(t *testing.T) {
	c := newTestCache(t)
	ctx := context.Background()

	ok, err := c.AcquireRefreshLock(ctx, "fam", "holder-a", time.Minute)
	if err != nil || !ok {
		t.Fatalf("first acquire: ok=%v err=%v", ok, err)
	}
	ok, _ = c.AcquireRefreshLock(ctx, "fam", "holder-b", time.Minute)
	if ok {
		t.Fatal("second acquire should fail while held")
	}
	// Wrong holder cannot release.
	if err := c.ReleaseRefreshLock(ctx, "fam", "holder-b"); err != nil {
		t.Fatal(err)
	}
	ok, _ = c.AcquireRefreshLock(ctx, "fam", "holder-c", time.Minute)
	if ok {
		t.Fatal("lock should survive a non-holder release")
	}
	// Right holder releases.
	if err := c.ReleaseRefreshLock(ctx, "fam", "holder-a"); err != nil {
		t.Fatal(err)
	}
	ok, _ = c.AcquireRefreshLock(ctx, "fam", "holder-c", time.Minute)
	if !ok {
		t.Fatal("lock should be free after the holder released")
	}
}

func TestRefreshResult(t *testing.T) {
	c := newTestCache(t)
	ctx := context.Background()

	got, err := c.GetRefreshResult(ctx, "fam")
	if err != nil || got != "" {
		t.Fatalf("absent result: got=%q err=%v", got, err)
	}
	if err := c.PutRefreshResult(ctx, "fam", "sealed-cookie", time.Minute); err != nil {
		t.Fatal(err)
	}
	got, err = c.GetRefreshResult(ctx, "fam")
	if err != nil || got != "sealed-cookie" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

func TestMeCache(t *testing.T) {
	c, client := newTestCacheWithClient(t)
	ctx := context.Background()

	body, err := c.GetMe(ctx, "user-1")
	if err != nil || body != nil {
		t.Fatalf("absent me: body=%q err=%v", body, err)
	}
	if err := c.PutMe(ctx, "user-1", []byte(`{"id":"user-1"}`), time.Minute); err != nil {
		t.Fatal(err)
	}
	body, err = c.GetMe(ctx, "user-1")
	if err != nil || string(body) != `{"id":"user-1"}` {
		t.Fatalf("body=%q err=%v", body, err)
	}

	// Key is versioned: a stale pre-deploy body must never leak into a post-deploy read.
	versioned, err := client.Get(ctx, "me:v4:user-1").Result()
	if err != nil || versioned != `{"id":"user-1"}` {
		t.Fatalf("PutMe must write the versioned key me:v4:<sub>: got=%q err=%v", versioned, err)
	}

	// A pre-versioning body (bare "me:" key, no version segment) must not be served.
	if err := client.Set(ctx, "me:user-2", []byte(`{"legacy":true}`), time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	legacy, err := c.GetMe(ctx, "user-2")
	if err != nil || legacy != nil {
		t.Fatalf("a legacy unversioned key must miss: body=%q err=%v", legacy, err)
	}

	if err := c.InvalidateMe(ctx, "user-1"); err != nil {
		t.Fatal(err)
	}
	body, err = c.GetMe(ctx, "user-1")
	if err != nil || body != nil {
		t.Fatalf("invalidated me should be gone: body=%q err=%v", body, err)
	}
}

func TestRecsCache(t *testing.T) {
	c := newTestCache(t)
	ctx := context.Background()

	body, err := c.GetRecs(ctx, "user-1")
	if err != nil || body != nil {
		t.Fatalf("absent recs: body=%q err=%v", body, err)
	}
	if err := c.PutRecs(ctx, "user-1", []byte(`{"degraded":false,"recommendations":[]}`), time.Minute); err != nil {
		t.Fatal(err)
	}
	body, err = c.GetRecs(ctx, "user-1")
	if err != nil || string(body) != `{"degraded":false,"recommendations":[]}` {
		t.Fatalf("body=%q err=%v", body, err)
	}
	if err := c.InvalidateRecs(ctx, "user-1"); err != nil {
		t.Fatal(err)
	}
	body, err = c.GetRecs(ctx, "user-1")
	if err != nil || body != nil {
		t.Fatalf("invalidated recs should be gone: body=%q err=%v", body, err)
	}
}

func TestDenylistEntriesExpire(t *testing.T) {
	c := newTestCache(t)
	ctx := context.Background()
	if err := c.DenylistAdd(ctx, []string{"jti-ttl"}, 200*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if hit, _ := c.DenylistHas(ctx, "jti-ttl"); !hit {
		t.Fatal("entry should exist before its TTL")
	}
	time.Sleep(400 * time.Millisecond)
	hit, err := c.DenylistHas(ctx, "jti-ttl")
	if err != nil || hit {
		t.Fatalf("entry should expire: hit=%v err=%v", hit, err)
	}
}

func TestRefreshLockExpires(t *testing.T) {
	c := newTestCache(t)
	ctx := context.Background()
	ok, err := c.AcquireRefreshLock(ctx, "fam", "holder-a", 200*time.Millisecond)
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	time.Sleep(400 * time.Millisecond)
	ok, err = c.AcquireRefreshLock(ctx, "fam", "holder-b", time.Minute)
	if err != nil || !ok {
		t.Fatalf("a crashed holder's lock must expire: ok=%v err=%v", ok, err)
	}
}

func TestAccessToken(t *testing.T) {
	c, client := newTestCacheWithClient(t)
	ctx := context.Background()

	if v, err := c.GetAccessToken(ctx, "key-1"); err != nil || v != "" {
		t.Fatalf("absent token: v=%q err=%v, want empty and nil", v, err)
	}
	if err := c.PutAccessToken(ctx, "key-1", "sealed-token", time.Minute); err != nil {
		t.Fatal(err)
	}
	if v, err := c.GetAccessToken(ctx, "key-1"); err != nil || v != "sealed-token" {
		t.Fatalf("stored token: v=%q err=%v", v, err)
	}
	if v, _ := c.GetAccessToken(ctx, "key-2"); v != "" {
		t.Fatalf("another session's key returned %q", v)
	}
	// The entry must not outlive the token it holds.
	if ttl := client.TTL(ctx, "session:access:key-1").Val(); ttl <= 0 || ttl > time.Minute {
		t.Fatalf("ttl = %v, want within (0, 1m]", ttl)
	}

	if err := c.DeleteAccessToken(ctx, "key-1"); err != nil {
		t.Fatal(err)
	}
	if v, _ := c.GetAccessToken(ctx, "key-1"); v != "" {
		t.Fatalf("deleted token still returned: %q", v)
	}
	if err := c.DeleteAccessToken(ctx, "key-1"); err != nil {
		t.Fatalf("deleting an absent token must not error: %v", err)
	}
}
