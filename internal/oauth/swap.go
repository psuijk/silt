package oauth

import (
	"context"
	"fmt"
	"sync"
)

// SwapSource is a TokenSource whose backing source can be replaced at runtime. A
// connector holds one at wiring time; the connection flow later swaps in a live
// RefreshSource once the user connects — so pulls start working without a restart, and
// the connector never learns whether it's connected yet.
//
// Until a source is set, Token errors (a clear "not connected" rather than a nil panic),
// so a pull before connecting fails loudly instead of silently.
type SwapSource struct {
	mu  sync.RWMutex
	src TokenSource
}

var _ TokenSource = (*SwapSource)(nil)

// Set replaces the backing source (nil clears it, marking the provider disconnected).
func (s *SwapSource) Set(src TokenSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.src = src
}

// Connected reports whether a backing source is currently set.
func (s *SwapSource) Connected() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.src != nil
}

// Token delegates to the current source, or errors if none is set yet.
func (s *SwapSource) Token(ctx context.Context) (string, error) {
	s.mu.RLock()
	src := s.src
	s.mu.RUnlock()
	if src == nil {
		return "", fmt.Errorf("oauth: not connected")
	}
	return src.Token(ctx)
}
