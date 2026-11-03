// Package session owns the post-handshake HPKE sealed session lifecycle.
package session

import (
	"errors"
	"fmt"
	"sync"

	"gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/internal/hpke"
)

// ErrNotEstablished is returned by Encrypt / Decrypt before Setup completes.
var ErrNotEstablished = errors.New("session not established")

// GCMTagLen is the AES-GCM authentication tag length on the wire.
const GCMTagLen = hpke.TagLen

// CryptoSession holds one HPKE sealed transport session.
//
// All methods are safe to call from multiple goroutines.
// ReplayWindow is how far below the highest push nonce seen a push is refused as a replay.
const ReplayWindow = 4096

type CryptoSession struct {
	mu             sync.Mutex
	sealed         *hpke.SealedSession
	pendingSealed  *hpke.SealedSession
	pendingConnID  uint64
	connID         uint64
	established    bool
	sendCounter    uint64
	seenRecvNonces map[uint64]struct{}
	recvHigh       uint64
}

// IsEstablished reports whether the HPKE session has completed setup.
func (s *CryptoSession) IsEstablished() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.established
}

// SessionID returns the server-assigned connection id (only valid once
// IsEstablished returns true).
func (s *CryptoSession) SessionID() (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.established {
		return 0, false
	}
	return s.connID, true
}

// NextNonce returns the value the next EncryptOrder would consume, without
// advancing the counter.
func (s *CryptoSession) NextNonce() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.established {
		return 1
	}
	return s.sendCounter
}

// BodyLengthForPlaintext returns the wire body_length for a plaintext payload.
func BodyLengthForPlaintext(plaintextLen int) (uint32, error) {
	n := plaintextLen + hpke.TagLen
	if n < 0 || n > int(^uint32(0)) {
		return 0, errors.New("encrypted body too large")
	}
	return uint32(n), nil
}

// Setup performs HPKE Base setup against the pinned sequencer public key.
// Returns the encapped key bytes to send in HpkeSetup. The session is not
// established until Establish confirms the peer reply.
func (s *CryptoSession) Setup(recipientPublic, account []byte, connID uint64) ([]byte, error) {
	if connID == 0 {
		return nil, errors.New("HPKE conn_id must be non-zero")
	}
	if len(account) != 32 {
		return nil, errors.New("account must be 32 bytes")
	}
	if len(recipientPublic) != hpke.KeyLen {
		return nil, errors.New("HPKE public key must be 32 bytes")
	}
	info := hpke.InfoForConn(account, connID)
	enc, sealed, err := hpke.SetupSession(recipientPublic, info)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.pendingSealed = sealed
	s.pendingConnID = connID
	s.mu.Unlock()
	return enc, nil
}

// Establish commits a pending HPKE setup after the sequencer confirms.
func (s *CryptoSession) Establish() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pendingSealed == nil {
		return errors.New("HPKE setup not pending peer confirmation")
	}
	s.sealed = s.pendingSealed
	s.connID = s.pendingConnID
	s.pendingSealed = nil
	s.pendingConnID = 0
	s.established = true
	s.sendCounter = 1
	s.seenRecvNonces = make(map[uint64]struct{})
	s.recvHigh = 0
	return nil
}

// AbortSetup discards a pending HPKE setup (timeout, rejection, or mismatch).
func (s *CryptoSession) AbortSetup() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pendingSealed = nil
	s.pendingConnID = 0
}

// EncryptOrder seals an order payload. buildAAD gets the send nonce and
// returns the encoded RequestHeader, so the header that is sent is the same
// bytes the ciphertext is bound to. Returns (aad, ciphertext).
func (s *CryptoSession) EncryptOrder(buildAAD func(nonce uint64) ([]byte, error), plaintext []byte) ([]byte, []byte, error) {
	s.mu.Lock()
	if !s.established || s.sealed == nil {
		s.mu.Unlock()
		return nil, nil, ErrNotEstablished
	}
	sealed := s.sealed
	nonce := s.sendCounter
	if nonce == ^uint64(0) {
		s.mu.Unlock()
		return nil, nil, errors.New("send nonce counter overflow")
	}
	s.sendCounter++
	s.mu.Unlock()

	aad, err := buildAAD(nonce)
	if err != nil {
		return nil, nil, err
	}
	nonceBytes := hpke.NonceFromU64(nonce)
	ct, err := sealed.SealC2S(nonceBytes[:], aad, plaintext)
	if err != nil {
		return nil, nil, err
	}
	return aad, ct, nil
}

// DecryptPush opens an encrypted push from the sequencer. aad is typically
// the protobuf-encoded ResponseHeader. nonce is the server-stamped counter.
func (s *CryptoSession) DecryptPush(nonce uint64, aad, ciphertext []byte) ([]byte, error) {
	s.mu.Lock()
	if !s.established || s.sealed == nil {
		s.mu.Unlock()
		return nil, ErrNotEstablished
	}
	if _, seen := s.seenRecvNonces[nonce]; seen || (s.recvHigh > ReplayWindow && nonce <= s.recvHigh-ReplayWindow) {
		s.mu.Unlock()
		return nil, fmt.Errorf("replay detected: push nonce %d already seen or too old", nonce)
	}
	sealed := s.sealed
	s.mu.Unlock()

	nonceBytes := hpke.NonceFromU64(nonce)
	pt, err := sealed.OpenS2C(nonceBytes[:], aad, ciphertext)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	if s.seenRecvNonces == nil {
		s.seenRecvNonces = make(map[uint64]struct{})
	}
	// Another goroutine may have opened the same nonce while the lock was free.
	if _, seen := s.seenRecvNonces[nonce]; seen {
		s.mu.Unlock()
		return nil, fmt.Errorf("replay detected: push nonce %d already seen or too old", nonce)
	}
	s.seenRecvNonces[nonce] = struct{}{}
	if nonce > s.recvHigh {
		s.recvHigh = nonce
	}
	if len(s.seenRecvNonces) > 2*ReplayWindow && s.recvHigh > ReplayWindow {
		floor := s.recvHigh - ReplayWindow
		for n := range s.seenRecvNonces {
			if n <= floor {
				delete(s.seenRecvNonces, n)
			}
		}
	}
	s.mu.Unlock()
	return pt, nil
}

// Reset clears all session state. Call between reconnects or on HPKE re-setup.
func (s *CryptoSession) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sealed = nil
	s.pendingSealed = nil
	s.pendingConnID = 0
	s.connID = 0
	s.established = false
	s.sendCounter = 1
	s.seenRecvNonces = nil
	s.recvHigh = 0
}
