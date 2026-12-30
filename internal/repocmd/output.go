package repocmd

import (
	"sync"
	"unicode/utf8"
)

const maxRuneContinuationBytes = utf8.UTFMax - 1

type tailBuffer struct {
	mu    sync.Mutex
	limit int
	data  []byte
	total int64
}

func newTailBuffer(limit int) *tailBuffer { return &tailBuffer{limit: limit} }

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.total += int64(len(p))
	if len(p) >= b.limit {
		b.data = append(b.data[:0], p[len(p)-b.limit:]...)
		return len(p), nil
	}
	b.data = append(b.data, p...)
	if len(b.data) > 2*b.limit {
		b.data = append(b.data[:0], b.data[len(b.data)-b.limit:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) tail() (string, int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := b.data[max(len(b.data)-b.limit, 0):]
	omitted := b.total - int64(len(kept))
	for skipped := 0; omitted > 0 && skipped < maxRuneContinuationBytes && len(kept) > 0 && !utf8.RuneStart(kept[0]); skipped++ {
		kept = kept[1:]
		omitted++
	}
	return string(kept), omitted
}
