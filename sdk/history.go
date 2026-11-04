package godark

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"strings"

	"google.golang.org/protobuf/proto"

	"gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/internal/bech32m"
	"gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/internal/hpke"
	sequencerpb "gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/proto/gdx/sequencer/v1"
)

var recordDomain = []byte("gdx-record/v1\x00")

const (
	viewingKeyHRP    = "gdxview"
	viewingKeyFormat = 1
	viewingKeyBytes  = 1 + 32 + 4 + 32
)

// OrderHistoryRow is one terminal order opened from sealed history.
type OrderHistoryRow = sequencerpb.OrderHistoryRow

// ViewingKey is a viewing key exported from the web app (Settings,
// Encryption). It opens every record sealed to KeyVersion and cannot trade.
type ViewingKey struct {
	Account    []byte
	KeyVersion uint32
	PrivateKey []byte
}

// ParseViewingKey parses the gdxview1... text:
// format | account | key_version (u32 BE) | private key.
func ParseViewingKey(text string) (ViewingKey, error) {
	hrp, payload, err := bech32m.Decode(strings.TrimSpace(text))
	if err != nil {
		return ViewingKey{}, err
	}
	if hrp != viewingKeyHRP || len(payload) != viewingKeyBytes || payload[0] != viewingKeyFormat {
		return ViewingKey{}, errors.New("not a GoDark viewing key")
	}
	return ViewingKey{
		Account:    bytes.Clone(payload[1:33]),
		KeyVersion: binary.BigEndian.Uint32(payload[33:37]),
		PrivateKey: bytes.Clone(payload[37:]),
	}, nil
}

// OpenBase opens one HPKE base ciphertext. Callers use it for a sealed
// record's content key. The private key and encapped key are 32 raw bytes.
func OpenBase(privateKey, encappedKey, info, ciphertext, aad []byte) ([]byte, error) {
	return hpke.OpenBase(privateKey, encappedKey, info, ciphertext, aad)
}

// OpenSealedRecord returns the plaintext inside one SealedRecord envelope.
// privateKey is the 32-byte viewing key.
func OpenSealedRecord(envelope, privateKey []byte) ([]byte, error) {
	var record sequencerpb.SealedRecord
	if err := proto.Unmarshal(envelope, &record); err != nil {
		return nil, err
	}
	if len(record.Account) != 32 {
		return nil, errors.New("record account must be 32 bytes")
	}
	var recipient *sequencerpb.SealedRecipient
	for _, r := range record.Recipients {
		if r.Kind == sequencerpb.RecipientKind_RECIPIENT_KIND_USER {
			recipient = r
			break
		}
	}
	if recipient == nil {
		return nil, errors.New("record has no key for this account")
	}
	aad := append(append([]byte{}, recordDomain...), record.Account...)
	aad = binary.BigEndian.AppendUint32(aad, uint32(record.Kind))
	aad = binary.BigEndian.AppendUint64(aad, record.LogOffset)
	aad = binary.BigEndian.AppendUint32(aad, record.KeyVersion)
	info := append(append([]byte{}, recordDomain...), record.Account...)
	info = binary.BigEndian.AppendUint32(info, uint32(sequencerpb.RecipientKind_RECIPIENT_KIND_USER))

	contentKey, err := hpke.OpenBase(privateKey, recipient.EncappedKey, info, recipient.WrappedKey, aad)
	if err != nil {
		return nil, err
	}
	defer clear(contentKey)
	block, err := aes.NewCipher(contentKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(record.Nonce) != gcm.NonceSize() {
		return nil, errors.New("record nonce must be 12 bytes")
	}
	return gcm.Open(nil, record.Nonce, record.Ciphertext, aad)
}

// OpenOrderHistory opens one order history envelope into its row.
func OpenOrderHistory(envelope, privateKey []byte) (*OrderHistoryRow, error) {
	plaintext, err := OpenSealedRecord(envelope, privateKey)
	if err != nil {
		return nil, err
	}
	var row OrderHistoryRow
	if err := proto.Unmarshal(plaintext, &row); err != nil {
		return nil, err
	}
	return &row, nil
}
