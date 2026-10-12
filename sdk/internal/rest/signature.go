package rest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strconv"
	"time"
)

const (
	// HeaderAPIKey carries the public key id (`gdk_` + 32 hex digits).
	HeaderAPIKey = "API-Key"
	// HeaderAPIPassphrase carries the key passphrase.
	HeaderAPIPassphrase = "API-Passphrase"
	// HeaderAPITimestamp is Unix time in milliseconds.
	HeaderAPITimestamp = "API-Timestamp"
	// HeaderAPISignature is the base64 HMAC-SHA256 of the request.
	HeaderAPISignature = "API-Signature"
)

// MaxClockSkew is the largest difference the edge accepts between
// API-Timestamp and its own clock.
const MaxClockSkew = 5 * time.Second

// Signer attaches HMAC headers to one protected REST request.
// The HMAC key is the raw 32-byte SHA-256 of the API secret UTF-8,
// which is what the edge stores. The secret itself is not sent.
type Signer struct {
	keyID      string
	passphrase string
	secretHash [32]byte
}

// NewSigner hashes secret for request signing. keyID, secret, and passphrase
// must already be non-empty.
func NewSigner(keyID, secret, passphrase string) *Signer {
	return &Signer{
		keyID:      keyID,
		passphrase: passphrase,
		secretHash: sha256.Sum256([]byte(secret)),
	}
}

// Sign returns the base64 HMAC-SHA256 of
// decimal timestamp_ms + HTTP method + path (including query) + raw body.
// An empty body contributes no bytes. The HMAC key is SHA-256(secret), not
// the hex encoding of that digest.
func Sign(secret string, timestampMs int64, method, path string, body []byte) string {
	sum := sha256.Sum256([]byte(secret))
	return signHash(sum[:], timestampMs, method, path, body)
}

func signHash(key []byte, timestampMs int64, method, path string, body []byte) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(strconv.FormatInt(timestampMs, 10)))
	_, _ = mac.Write([]byte(method))
	_, _ = mac.Write([]byte(path))
	_, _ = mac.Write(body)
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// Apply sets API-Key, API-Passphrase, API-Timestamp, and API-Signature.
// path is the path the client requests, including the query string.
func (s *Signer) Apply(req *http.Request, path string, body []byte, timestampMs int64) {
	if s == nil {
		return
	}
	req.Header.Set(HeaderAPIKey, s.keyID)
	req.Header.Set(HeaderAPIPassphrase, s.passphrase)
	req.Header.Set(HeaderAPITimestamp, strconv.FormatInt(timestampMs, 10))
	req.Header.Set(HeaderAPISignature, signHash(s.secretHash[:], timestampMs, req.Method, path, body))
}
