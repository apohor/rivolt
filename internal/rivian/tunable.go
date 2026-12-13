package rivian

import "sync/atomic"

// tunable is a package setting that tests change and that goroutines of running monitors read. A plain variable made that a data race (a
// monitor cancelled by one test is still winding down when the next test restores the value); the atomic makes it a safe read.
type tunable[T any] struct{ p atomic.Pointer[T] }

func newTunable[T any](v T) *tunable[T] {
	t := &tunable[T]{}
	t.p.Store(&v)
	return t
}

// Load returns the current value.
func (t *tunable[T]) Load() T { return *t.p.Load() }

// Store replaces the value.
func (t *tunable[T]) Store(v T) { t.p.Store(&v) }
