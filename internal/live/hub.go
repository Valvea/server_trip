package live

import (
	"encoding/json"
	"sync"
)

type memberSnapshot struct {
	MemberID   string          `json:"member_id"`
	MemberName string          `json:"member_name"`
	Position   json.RawMessage `json:"position,omitempty"`
}

type room struct {
	id        string
	mu        sync.RWMutex
	clients   map[*client]struct{}
	positions map[string]json.RawMessage
}

func newRoom(id string) *room {
	return &room{
		id:        id,
		clients:   make(map[*client]struct{}),
		positions: make(map[string]json.RawMessage),
	}
}

func (r *room) add(c *client) []memberSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()

	snapshot := make([]memberSnapshot, 0, len(r.clients))
	for existing := range r.clients {
		snapshot = append(snapshot, memberSnapshot{
			MemberID:   existing.memberID,
			MemberName: existing.memberName,
			Position:   append(json.RawMessage(nil), r.positions[existing.memberID]...),
		})
	}
	r.clients[c] = struct{}{}
	return snapshot
}

func (r *room) remove(c *client) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.clients, c)
	delete(r.positions, c.memberID)
	return len(r.clients)
}

func (r *room) setPosition(memberID string, payload json.RawMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.positions[memberID] = append(json.RawMessage(nil), payload...)
}

func (r *room) broadcast(payload []byte, except *client) {
	r.mu.RLock()
	recipients := make([]*client, 0, len(r.clients))
	for c := range r.clients {
		if c != except {
			recipients = append(recipients, c)
		}
	}
	r.mu.RUnlock()

	for _, c := range recipients {
		select {
		case c.send <- payload:
		default:
			c.closeSlowConsumer()
		}
	}
}

type hub struct {
	mu    sync.Mutex
	rooms map[string]*room
}

func newHub() *hub {
	return &hub{rooms: make(map[string]*room)}
}

func (h *hub) room(roomID string) *room {
	h.mu.Lock()
	defer h.mu.Unlock()
	if existing := h.rooms[roomID]; existing != nil {
		return existing
	}
	created := newRoom(roomID)
	h.rooms[roomID] = created
	return created
}

func (h *hub) removeIfEmpty(target *room) {
	h.mu.Lock()
	defer h.mu.Unlock()
	target.mu.RLock()
	empty := len(target.clients) == 0
	target.mu.RUnlock()
	if empty && h.rooms[target.id] == target {
		delete(h.rooms, target.id)
	}
}

func (h *hub) closeAll() {
	h.mu.Lock()
	rooms := make([]*room, 0, len(h.rooms))
	for _, current := range h.rooms {
		rooms = append(rooms, current)
	}
	h.rooms = make(map[string]*room)
	h.mu.Unlock()

	for _, current := range rooms {
		current.broadcast([]byte(`{"type":"server_shutdown"}`), nil)
		current.mu.RLock()
		clients := make([]*client, 0, len(current.clients))
		for c := range current.clients {
			clients = append(clients, c)
		}
		current.mu.RUnlock()
		for _, c := range clients {
			c.closeServerShutdown()
		}
	}
}
