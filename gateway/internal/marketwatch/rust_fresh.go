package marketwatch

import (
	"context"
	"strings"
	"sync"
	"time"
)

// StreamSource 是 Rust 行情心跳的最小接口（由 adapter.RustExitEngine 实现）。
type StreamSource interface {
	Streams(ctx context.Context) ([]StreamStatusLike, error)
}

// StreamStatusLike 与 adapter.StreamStatus 字段对齐，避免包循环依赖。
type StreamStatusLike struct {
	Symbol       string
	Connected    bool
	LastTickTsMs int64
}

type rustFreshness struct {
	src StreamSource

	mu   sync.RWMutex
	last map[string]time.Time

	startOnce sync.Once
}

// NewRustFreshness 构造第二路心跳源：后台每 2s 拉一次 Rust feed 心跳，
// 返回的回调只读本地缓存，供巡检在锁内安全调用。
func NewRustFreshness(src StreamSource) func(string) (time.Time, bool) {
	r := &rustFreshness{src: src, last: make(map[string]time.Time)}
	r.startOnce.Do(func() { go r.loop() })
	return r.lookup
}

func (r *rustFreshness) loop() {
	tk := time.NewTicker(2 * time.Second)
	defer tk.Stop()
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		streams, err := r.src.Streams(ctx)
		cancel()
		if err == nil {
			r.mu.Lock()
			for _, st := range streams {
				if st.LastTickTsMs <= 0 {
					continue
				}
				r.last[strings.ToUpper(st.Symbol)] = time.UnixMilli(st.LastTickTsMs)
			}
			r.mu.Unlock()
		}
		<-tk.C
	}
}

func (r *rustFreshness) lookup(symbol string) (time.Time, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ts, ok := r.last[strings.ToUpper(symbol)]
	return ts, ok
}
