package adapter

import (
	"context"
	"strings"

	"github.com/xiaotian-quant/gateway/internal/marketwatch"
)

// rustStreamSource 把 Rust 出口引擎的健康心跳适配成 marketwatch 需要的形状。
type rustStreamSource struct{ e *RustExitEngine }

// AsStreamSource 暴露第二路行情心跳给新鲜度巡检（nil 安全）。
func AsStreamSource(e *RustExitEngine) marketwatch.StreamSource {
	if e == nil {
		return nil
	}
	return rustStreamSource{e: e}
}

func (r rustStreamSource) Streams(ctx context.Context) ([]marketwatch.StreamStatusLike, error) {
	sts, err := r.e.Streams(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]marketwatch.StreamStatusLike, 0, len(sts))
	for _, st := range sts {
		out = append(out, marketwatch.StreamStatusLike{
			Symbol:       strings.ToUpper(st.Symbol),
			Connected:    st.Connected,
			LastTickTsMs: st.LastTickTsMs,
		})
	}
	return out, nil
}
