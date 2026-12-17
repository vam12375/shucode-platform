package events

import (
	"context"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
)

type snapshotEntry[T any] struct {
	value    T
	loadedAt time.Time
	ready    bool
}

// Snapshot 将一次并发加载的结果发布为不可变快照，并在配置事件失效时阻止旧结果写回。
type Snapshot[T any] struct {
	entry atomic.Pointer[snapshotEntry[T]]
	load  singleflight.Group
}

func (s *Snapshot[T]) Invalidate() {
	// 使用不同的空快照标记每次失效，即使第一次加载尚未完成也能阻止其写回。
	s.entry.Store(&snapshotEntry[T]{})
}

func (s *Snapshot[T]) Get(ctx context.Context, now func() time.Time, ttl, timeout time.Duration, build func(context.Context) (T, error)) (T, error) {
	for {
		if entry := s.entry.Load(); entry != nil && entry.ready && now().Sub(entry.loadedAt) < ttl {
			return entry.value, nil
		}
		result, err, _ := s.load.Do("", func() (any, error) {
			previous := s.entry.Load()
			if previous != nil && previous.ready && now().Sub(previous.loadedAt) < ttl {
				return previous, nil
			}
			loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
			defer cancel()
			value, err := build(loadCtx)
			if err != nil {
				return nil, err
			}
			entry := &snapshotEntry[T]{value: value, loadedAt: now(), ready: true}
			if !s.entry.CompareAndSwap(previous, entry) {
				return (*snapshotEntry[T])(nil), nil
			}
			return entry, nil
		})
		if err != nil {
			var zero T
			return zero, err
		}
		if entry := result.(*snapshotEntry[T]); entry != nil && s.entry.Load() == entry {
			return entry.value, nil
		}
		if err := ctx.Err(); err != nil {
			var zero T
			return zero, err
		}
	}
}
