package live

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	maxRequestBytes = 16 << 10
	maxMessageBytes = 16 << 10
)

type Config struct {
	SigningSecret  []byte
	AllowedOrigins string
	Logger         *slog.Logger
}

type Server struct {
	signer   *tokenSigner
	hub      *hub
	logger   *slog.Logger
	upgrader websocket.Upgrader
	mux      *http.ServeMux
	now      func() time.Time
}

func NewServer(config Config) (*Server, error) {
	signer, err := newTokenSigner(config.SigningSecret)
	if err != nil {
		return nil, err
	}
	logger := config.Logger
	if logger == nil {
		logger = slog.Default()
	}

	allowed := parseAllowedOrigins(config.AllowedOrigins)
	server := &Server{
		signer: signer,
		hub:    newHub(),
		logger: logger,
		mux:    http.NewServeMux(),
		now:    time.Now,
		upgrader: websocket.Upgrader{
			HandshakeTimeout: 8 * time.Second,
			CheckOrigin: func(r *http.Request) bool {
				origin := r.Header.Get("Origin")
				if origin == "" || allowed["*"] {
					return true
				}
				return allowed[origin]
			},
		},
	}
	server.routes()
	return server, nil
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /health", s.handleHealth)
	s.mux.HandleFunc("POST /api/v1/groups", s.handleCreateGroup)
	s.mux.HandleFunc("POST /api/v1/groups/join", s.handleJoinGroup)
	s.mux.HandleFunc("GET /api/v1/live", s.handleLive)
}

func (s *Server) Handler() http.Handler {
	return s.withCommonHeaders(s.mux)
}

func (s *Server) Close() {
	s.hub.closeAll()
}

func (s *Server) withCommonHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"service": "enduro-live",
		"time":    s.now().UTC().Format(time.RFC3339),
	})
}

type createGroupRequest struct {
	OwnerName string `json:"owner_name"`
	TTLHours  int    `json:"ttl_hours"`
}

type joinGroupRequest struct {
	InviteToken string `json:"invite_token"`
	Name        string `json:"name"`
}

type memberCredentials struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Token string `json:"token"`
}

type groupResponse struct {
	RoomID       string            `json:"room_id"`
	ExpiresAt    string            `json:"expires_at"`
	InviteToken  string            `json:"invite_token,omitempty"`
	Member       memberCredentials `json:"member"`
	WebSocketURL string            `json:"websocket_url"`
}

func (s *Server) handleCreateGroup(w http.ResponseWriter, r *http.Request) {
	var request createGroupRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	request.OwnerName = cleanName(request.OwnerName)
	if request.OwnerName == "" {
		writeError(w, http.StatusBadRequest, "owner_name is required")
		return
	}
	if request.TTLHours == 0 {
		request.TTLHours = 24
	}
	if request.TTLHours < 1 || request.TTLHours > 48 {
		writeError(w, http.StatusBadRequest, "ttl_hours must be between 1 and 48")
		return
	}

	roomID, err := randomRoomID()
	if err != nil {
		s.internalError(w, err)
		return
	}
	memberID, err := randomHex(8)
	if err != nil {
		s.internalError(w, err)
		return
	}
	nonce, err := randomHex(12)
	if err != nil {
		s.internalError(w, err)
		return
	}
	expiresAt := s.now().UTC().Add(time.Duration(request.TTLHours) * time.Hour)

	inviteToken, err := s.signer.sign(tokenClaims{
		Type:      tokenTypeInvite,
		RoomID:    roomID,
		ExpiresAt: expiresAt.Unix(),
		Nonce:     nonce,
	})
	if err != nil {
		s.internalError(w, err)
		return
	}
	memberToken, err := s.signer.sign(tokenClaims{
		Type:       tokenTypeMember,
		RoomID:     roomID,
		MemberID:   memberID,
		MemberName: request.OwnerName,
		ExpiresAt:  expiresAt.Unix(),
		Nonce:      nonce,
	})
	if err != nil {
		s.internalError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, groupResponse{
		RoomID:      roomID,
		ExpiresAt:   expiresAt.Format(time.RFC3339),
		InviteToken: inviteToken,
		Member: memberCredentials{
			ID:    memberID,
			Name:  request.OwnerName,
			Token: memberToken,
		},
		WebSocketURL: "/api/v1/live",
	})
}

func (s *Server) handleJoinGroup(w http.ResponseWriter, r *http.Request) {
	var request joinGroupRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	request.Name = cleanName(request.Name)
	if request.Name == "" || request.InviteToken == "" {
		writeError(w, http.StatusBadRequest, "invite_token and name are required")
		return
	}
	invite, err := s.signer.verify(request.InviteToken, tokenTypeInvite, s.now())
	if err != nil {
		s.writeTokenError(w, err)
		return
	}
	memberID, err := randomHex(8)
	if err != nil {
		s.internalError(w, err)
		return
	}
	memberToken, err := s.signer.sign(tokenClaims{
		Type:       tokenTypeMember,
		RoomID:     invite.RoomID,
		MemberID:   memberID,
		MemberName: request.Name,
		ExpiresAt:  invite.ExpiresAt,
		Nonce:      invite.Nonce,
	})
	if err != nil {
		s.internalError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, groupResponse{
		RoomID:    invite.RoomID,
		ExpiresAt: time.Unix(invite.ExpiresAt, 0).UTC().Format(time.RFC3339),
		Member: memberCredentials{
			ID:    memberID,
			Name:  request.Name,
			Token: memberToken,
		},
		WebSocketURL: "/api/v1/live",
	})
}

func (s *Server) writeTokenError(w http.ResponseWriter, err error) {
	if errors.Is(err, errExpiredToken) {
		writeError(w, http.StatusGone, "invite expired")
		return
	}
	writeError(w, http.StatusUnauthorized, "invalid invite")
}

func (s *Server) internalError(w http.ResponseWriter, err error) {
	s.logger.Error("request failed", "error", err)
	writeError(w, http.StatusInternalServerError, "internal server error")
}

func cleanName(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	runes := []rune(value)
	if len(runes) > 40 {
		runes = runes[:40]
	}
	return string(runes)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func parseAllowedOrigins(value string) map[string]bool {
	result := make(map[string]bool)
	if strings.TrimSpace(value) == "" {
		result["*"] = true
		return result
	}
	for _, origin := range strings.Split(value, ",") {
		result[strings.TrimSpace(origin)] = true
	}
	return result
}

type client struct {
	server     *Server
	room       *room
	conn       *websocket.Conn
	memberID   string
	memberName string
	send       chan []byte
	done       chan struct{}
	closeOnce  sync.Once
}

func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	token := bearerToken(r.Header.Get("Authorization"))
	claims, err := s.signer.verify(token, tokenTypeMember, s.now())
	if err != nil || claims.MemberID == "" || claims.MemberName == "" {
		writeError(w, http.StatusUnauthorized, "valid member bearer token required")
		return
	}

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.Warn("websocket upgrade failed", "error", err)
		return
	}
	conn.SetReadLimit(maxMessageBytes)

	currentRoom := s.hub.room(claims.RoomID)
	c := &client{
		server:     s,
		room:       currentRoom,
		conn:       conn,
		memberID:   claims.MemberID,
		memberName: claims.MemberName,
		send:       make(chan []byte, 32),
		done:       make(chan struct{}),
	}
	snapshot := currentRoom.add(c)

	welcome, _ := json.Marshal(map[string]any{
		"type":        "welcome",
		"room_id":     claims.RoomID,
		"member_id":   claims.MemberID,
		"members":     snapshot,
		"server_time": s.now().UTC().Format(time.RFC3339Nano),
	})
	c.send <- welcome
	c.broadcastEvent("member_joined", map[string]any{
		"member_id":   c.memberID,
		"member_name": c.memberName,
	})

	go c.writeLoop()
	c.readLoop()
}

func bearerToken(header string) string {
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(header, prefix))
}

type inboundEvent struct {
	Type      string   `json:"type"`
	Lat       *float64 `json:"lat,omitempty"`
	Lon       *float64 `json:"lon,omitempty"`
	Speed     *float64 `json:"speed,omitempty"`
	Heading   *float64 `json:"heading,omitempty"`
	Accuracy  *float64 `json:"accuracy,omitempty"`
	Timestamp int64    `json:"timestamp,omitempty"`
	Message   string   `json:"message,omitempty"`
}

func (c *client) readLoop() {
	defer c.disconnect()
	c.conn.SetReadDeadline(time.Now().Add(70 * time.Second))
	c.conn.SetPongHandler(func(string) error {
		c.conn.SetReadDeadline(time.Now().Add(70 * time.Second))
		return nil
	})

	var lastLocation time.Time
	for {
		_, payload, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var event inboundEvent
		if json.Unmarshal(payload, &event) != nil {
			c.sendError("invalid_event", "event must be valid JSON")
			continue
		}

		switch event.Type {
		case "location_update":
			if time.Since(lastLocation) < 500*time.Millisecond {
				continue
			}
			if message := validateLocation(event); message != "" {
				c.sendError("invalid_location", message)
				continue
			}
			lastLocation = time.Now()
			envelope, _ := json.Marshal(map[string]any{
				"type":        "location_update",
				"member_id":   c.memberID,
				"member_name": c.memberName,
				"lat":         *event.Lat,
				"lon":         *event.Lon,
				"speed":       numberOrZero(event.Speed),
				"heading":     numberOrZero(event.Heading),
				"accuracy":    numberOrZero(event.Accuracy),
				"timestamp":   event.Timestamp,
			})
			c.room.setPosition(c.memberID, envelope)
			c.room.broadcast(envelope, c)
		case "sos":
			envelope, _ := json.Marshal(map[string]any{
				"type":        "sos",
				"member_id":   c.memberID,
				"member_name": c.memberName,
				"lat":         event.Lat,
				"lon":         event.Lon,
				"message":     cleanMessage(event.Message),
				"timestamp":   event.Timestamp,
			})
			c.room.broadcast(envelope, nil)
		case "ping":
			response, _ := json.Marshal(map[string]any{
				"type":        "pong",
				"timestamp":   event.Timestamp,
				"server_time": c.server.now().UTC().Format(time.RFC3339Nano),
			})
			c.send <- response
		default:
			c.sendError("unsupported_event", "unsupported event type")
		}
	}
}

func validateLocation(event inboundEvent) string {
	if event.Lat == nil || event.Lon == nil {
		return "lat and lon are required"
	}
	if !finite(*event.Lat) || !finite(*event.Lon) || *event.Lat < -90 || *event.Lat > 90 || *event.Lon < -180 || *event.Lon > 180 {
		return "coordinates are outside valid bounds"
	}
	for _, optional := range []*float64{event.Speed, event.Heading, event.Accuracy} {
		if optional != nil && !finite(*optional) {
			return "numeric fields must be finite"
		}
	}
	if event.Speed != nil && (*event.Speed < 0 || *event.Speed > 200) {
		return "speed must be between 0 and 200 m/s"
	}
	if event.Heading != nil && (*event.Heading < 0 || *event.Heading >= 360) {
		return "heading must be between 0 and 360 degrees"
	}
	if event.Accuracy != nil && (*event.Accuracy < 0 || *event.Accuracy > 10000) {
		return "accuracy must be between 0 and 10000 meters"
	}
	return ""
}

func finite(value float64) bool {
	return !math.IsInf(value, 0) && !math.IsNaN(value)
}

func numberOrZero(value *float64) float64 {
	if value == nil {
		return 0
	}
	return *value
}

func cleanMessage(value string) string {
	runes := []rune(strings.TrimSpace(value))
	if len(runes) > 200 {
		runes = runes[:200]
	}
	return string(runes)
}

func (c *client) writeLoop() {
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case payload, ok := <-c.send:
			if !ok {
				return
			}
			c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.TextMessage, payload); err != nil {
				c.disconnect()
				return
			}
		case <-ticker.C:
			c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.PingMessage, []byte(strconv.FormatInt(time.Now().Unix(), 10))); err != nil {
				c.disconnect()
				return
			}
		}
	}
}

func (c *client) sendError(code, message string) {
	payload, _ := json.Marshal(map[string]string{
		"type":    "error",
		"code":    code,
		"message": message,
	})
	select {
	case c.send <- payload:
	default:
		c.closeSlowConsumer()
	}
}

func (c *client) broadcastEvent(eventType string, fields map[string]any) {
	fields["type"] = eventType
	payload, _ := json.Marshal(fields)
	c.room.broadcast(payload, c)
}

func (c *client) disconnect() {
	c.closeOnce.Do(func() {
		left, _ := json.Marshal(map[string]any{
			"type":        "member_left",
			"member_id":   c.memberID,
			"member_name": c.memberName,
		})
		if c.room.remove(c) >= 0 {
			c.room.broadcast(left, c)
		}
		c.server.hub.removeIfEmpty(c.room)
		close(c.done)
		_ = c.conn.Close()
	})
}

func (c *client) closeSlowConsumer() {
	_ = c.conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "client too slow"),
		time.Now().Add(time.Second),
	)
	c.disconnect()
}

func (c *client) closeServerShutdown() {
	_ = c.conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseGoingAway, "server restarting"),
		time.Now().Add(time.Second),
	)
	c.disconnect()
}

func (c *client) String() string {
	return fmt.Sprintf("%s/%s", c.room.id, c.memberID)
}
