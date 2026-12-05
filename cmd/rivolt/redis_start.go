package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"
)

// pingRedisUntilUp pings rdb until it answers and reports whether it did. With startWait > 0 it gives up after about
// startWait (a short, doubling step: a new pod's first dial can be refused for a moment while the network policy is
// programmed for it); with startWait == 0 it keeps going, the wait doubling up to maxStep, until it answers or ctx is
// done. what names the Redis user in the log lines.
func pingRedisUntilUp(ctx context.Context, rdb *redis.Client, startWait, maxStep time.Duration, logger *slog.Logger, what string) bool {
	start := time.Now()
	step := 100 * time.Millisecond
	var err error
	for attempt := 0; ctx.Err() == nil; attempt++ {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = rdb.Ping(pctx).Err()
		cancel()
		if err == nil {
			if attempt > 0 {
				logger.Info(what+": redis reachable", "after", time.Since(start).Round(time.Millisecond).String())
			}
			return true
		}
		if startWait > 0 && time.Since(start)+step > startWait {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(step):
		}
		if step *= 2; step > maxStep {
			step = maxStep
		}
	}
	if err != nil && ctx.Err() == nil {
		logger.Warn(what+": redis unreachable; retrying in the background", "waited", time.Since(start).Round(time.Millisecond).String(), "err", err.Error())
	}
	return false
}
