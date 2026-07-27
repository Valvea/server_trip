package live

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const testSecret = "0123456789abcdef0123456789abcdef"

func newTestServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	api, err := NewServer(Config{
		SigningSecret: []byte(testSecret),
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler())
	t.Cleanup(func() {
		api.Close()
		server.Close()
	})
	return api, server
}

func postJSON(t *testing.T, url string, body any, target any) int {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.Post(url, "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if target != nil {
		if err := json.NewDecoder(response.Body).Decode(target); err != nil {
			t.Fatal(err)
		}
	}
	return response.StatusCode
}

func TestCreateJoinAndRelayLocations(t *testing.T) {
	_, testServer := newTestServer(t)

	var owner groupResponse
	if status := postJSON(t, testServer.URL+"/api/v1/groups", createGroupRequest{
		OwnerName: "Валера",
		TTLHours:  2,
	}, &owner); status != http.StatusCreated {
		t.Fatalf("create status = %d", status)
	}
	if !strings.HasPrefix(owner.RoomID, "ENDURO-") || owner.InviteToken == "" || owner.Member.Token == "" {
		t.Fatalf("unexpected create response: %+v", owner)
	}

	var guest groupResponse
	if status := postJSON(t, testServer.URL+"/api/v1/groups/join", joinGroupRequest{
		InviteToken: owner.InviteToken,
		Name:        "Андрей",
	}, &guest); status != http.StatusOK {
		t.Fatalf("join status = %d", status)
	}
	if guest.RoomID != owner.RoomID {
		t.Fatalf("joined different room: %s != %s", guest.RoomID, owner.RoomID)
	}

	ownerConn := dialWS(t, testServer.URL, owner.Member.Token)
	defer ownerConn.Close()
	readType(t, ownerConn, "welcome")

	guestConn := dialWS(t, testServer.URL, guest.Member.Token)
	defer guestConn.Close()
	readType(t, guestConn, "welcome")
	readType(t, ownerConn, "member_joined")

	location := map[string]any{
		"type":      "location_update",
		"lat":       55.7512,
		"lon":       37.6184,
		"speed":     6.5,
		"heading":   132,
		"accuracy":  7,
		"timestamp": time.Now().Unix(),
	}
	if err := guestConn.WriteJSON(location); err != nil {
		t.Fatal(err)
	}

	var received map[string]any
	if err := ownerConn.ReadJSON(&received); err != nil {
		t.Fatal(err)
	}
	if received["type"] != "location_update" || received["member_name"] != "Андрей" {
		t.Fatalf("unexpected relay: %#v", received)
	}
}

func TestExpiredInviteIsRejected(t *testing.T) {
	api, testServer := newTestServer(t)
	fixed := time.Date(2026, 7, 27, 12, 0, 0, 0, time.UTC)
	api.now = func() time.Time { return fixed }

	token, err := api.signer.sign(tokenClaims{
		Type:      tokenTypeInvite,
		RoomID:    "ENDURO-TEST",
		ExpiresAt: fixed.Add(-time.Minute).Unix(),
		Nonce:     "expired",
	})
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]string
	status := postJSON(t, testServer.URL+"/api/v1/groups/join", joinGroupRequest{
		InviteToken: token,
		Name:        "Макс",
	}, &body)
	if status != http.StatusGone {
		t.Fatalf("status = %d, body = %#v", status, body)
	}
}

func TestLiveRequiresBearerToken(t *testing.T) {
	_, testServer := newTestServer(t)
	response, err := http.Get(testServer.URL + "/api/v1/live")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d", response.StatusCode)
	}
}

func dialWS(t *testing.T, httpURL, token string) *websocket.Conn {
	t.Helper()
	headers := http.Header{"Authorization": []string{"Bearer " + token}}
	conn, response, err := websocket.DefaultDialer.Dial(
		"ws"+strings.TrimPrefix(httpURL, "http")+"/api/v1/live",
		headers,
	)
	if err != nil {
		if response != nil {
			t.Fatalf("websocket dial failed with status %d: %v", response.StatusCode, err)
		}
		t.Fatal(err)
	}
	return conn
}

func readType(t *testing.T, conn *websocket.Conn, expected string) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var event map[string]any
	if err := conn.ReadJSON(&event); err != nil {
		t.Fatal(err)
	}
	if event["type"] != expected {
		t.Fatalf("event type = %v, want %s", event["type"], expected)
	}
}
