package agent

import (
	"strings"
	"sync"
)

// tailMax is how many bytes of a command's output a tailBuffer keeps.
const tailMax = 2048

// tailBuffer keeps the last tailMax bytes written to it, for error messages.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - tailMax; over > 0 {
		b.buf = b.buf[over:]
	}
	return len(p), nil
}

// String returns the kept output without surrounding white space.
func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.buf))
}
