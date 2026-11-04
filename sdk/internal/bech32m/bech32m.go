// Package bech32m decodes BIP-350 bech32m strings without the 90-character
// limit, as the web app's viewing key export encodes them.
package bech32m

import (
	"errors"
	"strings"
)

const (
	charset = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"
	bech32m = 0x2bc830a3
)

var gen = [5]uint32{0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3}

func polymod(values []byte) uint32 {
	chk := uint32(1)
	for _, v := range values {
		top := chk >> 25
		chk = (chk&0x1ffffff)<<5 ^ uint32(v)
		for i := 0; i < 5; i++ {
			if (top>>i)&1 == 1 {
				chk ^= gen[i]
			}
		}
	}
	return chk
}

// Decode returns the human-readable prefix and the 8-bit payload.
func Decode(text string) (string, []byte, error) {
	if text != strings.ToLower(text) && text != strings.ToUpper(text) {
		return "", nil, errors.New("bech32m: mixed case")
	}
	text = strings.ToLower(text)
	pos := strings.LastIndexByte(text, '1')
	if pos < 1 || pos+7 > len(text) {
		return "", nil, errors.New("bech32m: missing separator or checksum")
	}
	hrp, data := text[:pos], text[pos+1:]
	values := make([]byte, 0, 2*len(hrp)+1+len(data))
	for i := 0; i < len(hrp); i++ {
		values = append(values, hrp[i]>>5)
	}
	values = append(values, 0)
	for i := 0; i < len(hrp); i++ {
		values = append(values, hrp[i]&31)
	}
	words := make([]byte, len(data))
	for i := 0; i < len(data); i++ {
		w := strings.IndexByte(charset, data[i])
		if w < 0 {
			return "", nil, errors.New("bech32m: invalid character")
		}
		words[i] = byte(w)
	}
	if polymod(append(values, words...)) != bech32m {
		return "", nil, errors.New("bech32m: checksum does not match")
	}
	var acc uint32
	var bits uint
	out := make([]byte, 0, len(words)*5/8)
	for _, w := range words[:len(words)-6] {
		acc = acc<<5 | uint32(w)
		bits += 5
		if bits >= 8 {
			bits -= 8
			out = append(out, byte(acc>>bits))
		}
	}
	if bits >= 5 || acc&(1<<bits-1) != 0 {
		return "", nil, errors.New("bech32m: bad padding")
	}
	return hrp, out, nil
}
