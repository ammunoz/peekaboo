// Package model holds shared wire-level helpers and identifiers.
package model

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// AuthTranscript builds the mutual-HMAC transcript.
func Transcript(gameID, serverID, keyID, clientNonce, serverNonce string) string {
	return "peekaboo-auth-v1\n" + gameID + "\n" + serverID + "\n" + keyID + "\n" +
		clientNonce + "\n" + serverNonce
}

// Proof computes the base64url (no padding) HMAC-SHA256 proof for one side.
// side is "C" for the game/client proof or "S" for the service proof. The
// transcript argument is the string returned by Transcript.
func Proof(secret []byte, side string, transcript string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(side + "\n" + transcript))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// AuthKey is the parsed contents of a key file.
type AuthKey struct {
	KeyID  string `json:"key_id"`
	Secret string `json:"secret"`
}

// DecodeAuthKey parses a key file's JSON and decodes its base64url secret.
func DecodeAuthKey(data []byte) (keyID string, secret []byte, err error) {
	var k AuthKey
	if err := json.Unmarshal(data, &k); err != nil {
		return "", nil, fmt.Errorf("auth key: invalid JSON: %w", err)
	}
	if k.KeyID == "" {
		return "", nil, errors.New("auth key: key_id is required")
	}
	secret, err = base64.RawURLEncoding.DecodeString(k.Secret)
	if err != nil {
		return "", nil, fmt.Errorf("auth key: invalid secret: %w", err)
	}
	if len(secret) != 32 {
		return "", nil, fmt.Errorf("auth key: secret must decode to 32 bytes, got %d", len(secret))
	}
	return k.KeyID, secret, nil
}

// LoadAuthKey reads a key file from disk.
func LoadAuthKey(path string) (keyID string, secret []byte, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	return DecodeAuthKey(data)
}
