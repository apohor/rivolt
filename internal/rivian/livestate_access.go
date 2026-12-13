package rivian

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// AccessRefusedTTL is how long a published "refused" mark lives without being refreshed. The pod that owns the vehicle refreshes it every
// liveStateSnapshotInterval while the vehicle is refused, so a dead owner's mark ages out like its state snapshot does; the next owner
// reads it at takeover and carries it on.
const AccessRefusedTTL = LiveStateSnapshotTTL

// AccessStore keeps a vehicle's refused mark where every replica can read it. Optional on a LiveStateStore (a type assertion), so a store
// without it leaves the state in the owning pod's memory only.
type AccessStore interface {
	GetAccessRefused(ctx context.Context, vehicleID string) (bool, error)
	PutAccessRefused(ctx context.Context, vehicleID string, ttl time.Duration) error
	ClearAccessRefused(ctx context.Context, vehicleID string) error
}

func (s *RedisLiveStateStore) refusedKey(vehicleID string) string {
	return s.key(vehicleID) + ":refused"
}

func (s *RedisLiveStateStore) GetAccessRefused(ctx context.Context, vehicleID string) (bool, error) {
	if s == nil || s.rdb == nil {
		return false, nil
	}
	n, err := s.rdb.Exists(ctx, s.refusedKey(vehicleID)).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return false, fmt.Errorf("get access refused: %w", err)
	}
	return n > 0, nil
}

// PutAccessRefused writes through the same epoch check as the state snapshot, so a pod that lost the lease cannot re-mark a vehicle the new owner
// has cleared.
func (s *RedisLiveStateStore) PutAccessRefused(ctx context.Context, vehicleID string, ttl time.Duration) error {
	if s == nil || s.rdb == nil {
		return nil
	}
	return s.write(ctx, vehicleID, s.refusedKey(vehicleID), []byte("1"), ttl)
}

func (s *RedisLiveStateStore) ClearAccessRefused(ctx context.Context, vehicleID string) error {
	if s == nil || s.rdb == nil {
		return nil
	}
	return s.rdb.Del(ctx, s.refusedKey(vehicleID)).Err()
}

func (g *GatedLiveStateStore) GetAccessRefused(ctx context.Context, vehicleID string) (bool, error) {
	as, ok := g.inner.(AccessStore)
	if !ok || !g.usable() {
		return false, nil
	}
	var refused bool
	err := g.call(ctx, func(c context.Context) error {
		var e error
		refused, e = as.GetAccessRefused(c, vehicleID)
		return e
	})
	return refused && err == nil, err
}

func (g *GatedLiveStateStore) PutAccessRefused(ctx context.Context, vehicleID string, ttl time.Duration) error {
	as, ok := g.inner.(AccessStore)
	if !ok || !g.usable() {
		return nil
	}
	return g.call(ctx, func(c context.Context) error { return as.PutAccessRefused(c, vehicleID, ttl) })
}

func (g *GatedLiveStateStore) ClearAccessRefused(ctx context.Context, vehicleID string) error {
	as, ok := g.inner.(AccessStore)
	if !ok || !g.usable() {
		return nil
	}
	return g.call(ctx, func(c context.Context) error { return as.ClearAccessRefused(c, vehicleID) })
}

func (s *memLiveStateStore) GetAccessRefused(_ context.Context, vehicleID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refused[vehicleID], nil
}

func (s *memLiveStateStore) PutAccessRefused(_ context.Context, vehicleID string, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused == nil {
		s.refused = map[string]bool{}
	}
	s.refused[vehicleID] = true
	return nil
}

func (s *memLiveStateStore) ClearAccessRefused(_ context.Context, vehicleID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.refused, vehicleID)
	return nil
}
