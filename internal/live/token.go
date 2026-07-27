package live

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	tokenTypeInvite = "invite"
	tokenTypeMember = "member"
)

var (
	errInvalidToken = errors.New("invalid token")
	errExpiredToken = errors.New("token expired")
)

type tokenClaims struct {
	Type       string `json:"typ"`
	RoomID     string `json:"room_id"`
	MemberID   string `json:"member_id,omitempty"`
	MemberName string `json:"member_name,omitempty"`
	ExpiresAt  int64  `json:"exp"`
	Nonce      string `json:"nonce"`
}

type tokenSigner struct {
	secret []byte
}

func newTokenSigner(secret []byte) (*tokenSigner, error) {
	if len(secret) < 32 {
		return nil, errors.New("signing secret must contain at least 32 bytes")
	}
	return &tokenSigner{secret: append([]byte(nil), secret...)}, nil
}

func (s *tokenSigner) sign(claims tokenClaims) (string, error) {
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("marshal token: %w", err)
	}
	payloadPart := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(payloadPart))
	signature := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payloadPart + "." + signature, nil
}

func (s *tokenSigner) verify(token, expectedType string, now time.Time) (tokenClaims, error) {
	var claims tokenClaims
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return claims, errInvalidToken
	}

	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(parts[0]))
	expectedSignature := mac.Sum(nil)
	actualSignature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || !hmac.Equal(actualSignature, expectedSignature) {
		return claims, errInvalidToken
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || json.Unmarshal(payload, &claims) != nil {
		return claims, errInvalidToken
	}
	if claims.Type != expectedType || claims.RoomID == "" || claims.Nonce == "" {
		return claims, errInvalidToken
	}
	if now.Unix() >= claims.ExpiresAt {
		return claims, errExpiredToken
	}
	return claims, nil
}

func randomHex(bytesCount int) (string, error) {
	value := make([]byte, bytesCount)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func randomRoomID() (string, error) {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	value := make([]byte, 4)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	code := make([]byte, len(value))
	for i, b := range value {
		code[i] = alphabet[int(b)%len(alphabet)]
	}
	return "ENDURO-" + string(code), nil
}
