package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// The replay store's first ping is refused for a moment, then Redis answers: the store is not turned off.
func TestPingRedisUntilUpWaitsOutABriefRefusal(t *testing.T) {
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	addr := mr.Addr()
	mr.Close()
	t.Cleanup(mr.Close)
	rdb := redis.NewClient(&redis.Options{Addr: addr, DialTimeout: 50 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = rdb.Close() })
	go func() { time.Sleep(300 * time.Millisecond); _ = mr.StartAddr(addr) }()
	lg := slog.New(slog.NewTextHandler(io.Discard, nil))
	if !pingRedisUntilUp(context.Background(), rdb, 5*time.Second, 2*time.Second, lg, "test") {
		t.Fatal("gave up on a Redis that answered at 300ms")
	}
}

// startWait bounds the boot; startWait 0 keeps going until ctx ends.
func TestPingRedisUntilUpBounds(t *testing.T) {
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 20 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = rdb.Close() })
	lg := slog.New(slog.NewTextHandler(io.Discard, nil))
	start := time.Now()
	if pingRedisUntilUp(context.Background(), rdb, 300*time.Millisecond, 2*time.Second, lg, "test") {
		t.Fatal("up with nothing listening")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("startWait 300ms held for %v", d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if pingRedisUntilUp(ctx, rdb, 0, 50*time.Millisecond, lg, "test") {
		t.Fatal("up with nothing listening")
	}
}
