package engine

import (
	"encoding/json"
	"fmt"
	"sync"
)

// subBuffer 每个订阅者的缓冲帧数；写满说明客户端过慢，断开后由浏览器重连补齐。
const subBuffer = 4096

// Sub 一个 SSE 订阅。
type Sub struct {
	C      chan []byte
	execID string
	closed bool
}

// Hub 按执行 ID 分发事件，发布永不阻塞。
type Hub struct {
	mu   sync.Mutex
	subs map[string]map[*Sub]struct{}
}

// NewHub 创建事件分发器。
func NewHub() *Hub {
	return &Hub{subs: map[string]map[*Sub]struct{}{}}
}

// Frame 生成一帧 SSE 数据。
func Frame(event string, v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		data, _ = json.Marshal(map[string]string{"error": err.Error()})
	}
	return []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", event, data))
}

// subscribe 注册订阅并先放入 first 帧（调用方需持有执行锁以保证顺序）。
func (h *Hub) subscribe(execID string, first []byte) *Sub {
	s := &Sub{C: make(chan []byte, subBuffer), execID: execID}
	if first != nil {
		s.C <- first
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.subs[execID]
	if m == nil {
		m = map[*Sub]struct{}{}
		h.subs[execID] = m
	}
	m[s] = struct{}{}
	return s
}

// Unsubscribe 取消订阅。
func (h *Hub) Unsubscribe(s *Sub) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.removeLocked(s)
}

func (h *Hub) removeLocked(s *Sub) {
	if m := h.subs[s.execID]; m != nil {
		delete(m, s)
		if len(m) == 0 {
			delete(h.subs, s.execID)
		}
	}
	if !s.closed {
		s.closed = true
		close(s.C)
	}
}

// Publish 发布事件；订阅者缓冲已满时将其断开。
func (h *Hub) Publish(execID, event string, v any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.subs[execID]
	if len(m) == 0 {
		return
	}
	frame := Frame(event, v)
	for s := range m {
		select {
		case s.C <- frame:
		default:
			h.removeLocked(s)
		}
	}
}
