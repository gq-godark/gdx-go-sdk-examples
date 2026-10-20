package rest

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"net/http"
	"strconv"
	"time"
)

const (
	// HeaderAPIKey carries the public key id (`gdk_` + 32 hex digits).
	HeaderAPIKey = "API-Key"
	// HeaderAPITimestamp is Unix time in milliseconds.
	HeaderAPITimestamp = "API-Timestamp"
	// HeaderAPISignature is the base64 Ed25519 signature of the request.
	HeaderAPISignature = "API-Signature"
)

// MaxClockSkew is the largest difference the edge accepts between
// API-Timestamp and its own clock.
const MaxClockSkew = 5 * time.Second

// Signer attaches Ed25519 headers to one protected REST request.
type Signer struct {
	keyID string
	key   ed25519.PrivateKey
}

// ParsePKCS8PrivateKey decodes a PKCS#8 PEM Ed25519 private key.
func ParsePKCS8PrivateKey(pemText string) (ed25519.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, errors.New("invalid PKCS#8 PEM private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("PKCS#8 key is not Ed25519")
	}
	return key, nil
}

// NewSignerFromKey builds a signer from an already parsed key.
func NewSignerFromKey(keyID string, key ed25519.PrivateKey) *Signer {
	return &Signer{keyID: keyID, key: key}
}

// NewSigner parses pemText. keyID must already be non-empty.
func NewSigner(keyID, pemText string) (*Signer, error) {
	key, err := ParsePKCS8PrivateKey(pemText)
	if err != nil {
		return nil, err
	}
	return &Signer{keyID: keyID, key: key}, nil
}

// Sign returns the base64 Ed25519 signature of
// decimal timestamp_ms + HTTP method + path (including query) + raw body.
// An empty body contributes no bytes.
func Sign(key ed25519.PrivateKey, timestampMs int64, method, path string, body []byte) string {
	msg := make([]byte, 0, 32+len(method)+len(path)+len(body))
	msg = append(msg, strconv.FormatInt(timestampMs, 10)...)
	msg = append(msg, method...)
	msg = append(msg, path...)
	msg = append(msg, body...)
	return base64.StdEncoding.EncodeToString(ed25519.Sign(key, msg))
}

// Apply sets API-Key, API-Timestamp, and API-Signature.
// path is the path the client requests, including the query string.
func (s *Signer) Apply(req *http.Request, path string, body []byte, timestampMs int64) {
	if s == nil {
		return
	}
	req.Header.Set(HeaderAPIKey, s.keyID)
	req.Header.Set(HeaderAPITimestamp, strconv.FormatInt(timestampMs, 10))
	req.Header.Set(HeaderAPISignature, Sign(s.key, timestampMs, req.Method, path, body))
}
