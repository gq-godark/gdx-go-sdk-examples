package godark

import "gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/internal/hpke"

// OpenBase opens one HPKE base ciphertext. Callers use it for a sealed
// record's content key. The private key and encapped key are 32 raw bytes.
func OpenBase(privateKey, encappedKey, info, ciphertext, aad []byte) ([]byte, error) {
	return hpke.OpenBase(privateKey, encappedKey, info, ciphertext, aad)
}
