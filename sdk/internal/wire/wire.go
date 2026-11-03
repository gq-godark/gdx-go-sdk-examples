// Package wire encodes and decodes TradingWsBinaryFrame protobuf frames.
package wire

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"

	"google.golang.org/protobuf/proto"

	"gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/internal/hpke"
	commonpb "gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/proto/gdx/common/v1"
	edgepb "gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk/proto/gdx/edge/v1"
)

// DecodedBinary is a decoded TradingWsBinaryFrame body variant.
type DecodedBinary struct {
	Kind DecodedKind

	EncryptedPush  *edgepb.EncryptedEdgeResponse
	EncryptedOrder *edgepb.EncryptedEdgeRequest
	HpkeSetup      *edgepb.HpkeSetup
	HpkeSetupReply *edgepb.HpkeSetupReply
}

type DecodedKind int

const (
	DecodedIgnored DecodedKind = iota
	DecodedEncryptedPush
	DecodedEncryptedOrder
	DecodedHpkeSetup
	DecodedHpkeSetupReply
)

// EncodeHpkeSetup builds a TradingWsBinaryFrame with an HpkeSetup body.
func EncodeHpkeSetup(account []byte, connID uint64, encappedKey []byte) ([]byte, error) {
	frame := &edgepb.TradingWsBinaryFrame{
		Body: &edgepb.TradingWsBinaryFrame_HpkeSetup{
			HpkeSetup: &edgepb.HpkeSetup{
				Account:     account,
				ConnId:      connID,
				EncappedKey: encappedKey,
			},
		},
	}
	return proto.Marshal(frame)
}

// EncodeHpkeSetupReply builds a TradingWsBinaryFrame with an HpkeSetupReply body.
func EncodeHpkeSetupReply(connID uint64, established bool) ([]byte, error) {
	frame := &edgepb.TradingWsBinaryFrame{
		Body: &edgepb.TradingWsBinaryFrame_HpkeSetupReply{
			HpkeSetupReply: &edgepb.HpkeSetupReply{
				ConnId:      connID,
				Established: established,
			},
		},
	}
	return proto.Marshal(frame)
}

// EncryptedOrderRequest wraps header + ciphertext for the wire envelope.
func EncryptedOrderRequest(header *edgepb.RequestHeader, encryptedBody []byte) *edgepb.EncryptedEdgeRequest {
	return &edgepb.EncryptedEdgeRequest{
		Version:       hpke.WireVersion,
		Header:        header,
		EncryptedBody: encryptedBody,
	}
}

// EncodeEncryptedOrder builds a TradingWsBinaryFrame with an EncryptedOrder body.
func EncodeEncryptedOrder(req *edgepb.EncryptedEdgeRequest) ([]byte, error) {
	frame := &edgepb.TradingWsBinaryFrame{
		Body: &edgepb.TradingWsBinaryFrame_EncryptedOrder{
			EncryptedOrder: req,
		},
	}
	return proto.Marshal(frame)
}

// EncodeEncryptedPush builds a TradingWsBinaryFrame with an EncryptedPush body.
func EncodeEncryptedPush(resp *edgepb.EncryptedEdgeResponse) ([]byte, error) {
	frame := &edgepb.TradingWsBinaryFrame{
		Body: &edgepb.TradingWsBinaryFrame_EncryptedPush{
			EncryptedPush: resp,
		},
	}
	return proto.Marshal(frame)
}

// DecodeBinaryFrame parses a TradingWsBinaryFrame and returns the body variant.
func DecodeBinaryFrame(bytes []byte) (*DecodedBinary, error) {
	frame := &edgepb.TradingWsBinaryFrame{}
	if err := proto.Unmarshal(bytes, frame); err != nil {
		return nil, fmt.Errorf("decode TradingWsBinaryFrame: %w", err)
	}
	switch body := frame.Body.(type) {
	case *edgepb.TradingWsBinaryFrame_EncryptedPush:
		return &DecodedBinary{Kind: DecodedEncryptedPush, EncryptedPush: body.EncryptedPush}, nil
	case *edgepb.TradingWsBinaryFrame_HpkeSetupReply:
		return &DecodedBinary{Kind: DecodedHpkeSetupReply, HpkeSetupReply: body.HpkeSetupReply}, nil
	case *edgepb.TradingWsBinaryFrame_EncryptedOrder:
		return &DecodedBinary{Kind: DecodedEncryptedOrder, EncryptedOrder: body.EncryptedOrder}, nil
	case *edgepb.TradingWsBinaryFrame_HpkeSetup:
		return &DecodedBinary{Kind: DecodedHpkeSetup, HpkeSetup: body.HpkeSetup}, nil
	default:
		return &DecodedBinary{Kind: DecodedIgnored}, nil
	}
}

// EncryptedPushToMessage maps an EncryptedEdgeResponse to the transport.Message
// the client decrypt/dispatch path expects. It returns nil for a frame with no
// header or a correlation id that is not 16 bytes.
func EncryptedPushToMessage(push *edgepb.EncryptedEdgeResponse) map[string]any {
	h := push.GetHeader()
	if h == nil {
		return nil
	}
	messageType := responseMessageTypeString(int32(h.GetMessageType()))
	corr, ok := correlationIDDecimal(h.GetCorrelationId())
	if !ok {
		return nil
	}
	return map[string]any{
		"type":           "encrypted_push",
		"message_type":   messageType,
		"encrypted_body": base64.StdEncoding.EncodeToString(push.GetEncryptedBody()),
		"nonce":          h.GetNonce(),
		"fencing_epoch":  h.GetFencingEpoch(),
		"correlation_id": corr,
		"session_seq":    h.GetSessionSeq(),
		"conn_id":        h.GetConnId(),
		"body_length":    h.GetBodyLength(),
	}
}

func responseMessageTypeString(mt int32) string {
	if commonpb.ResponseMessageType(mt) == commonpb.ResponseMessageType_RESPONSE_MESSAGE_TYPE_ACCOUNT_SUMMARY_UPDATE {
		return "account_update"
	}
	name, ok := commonpb.ResponseMessageType_name[mt]
	if !ok || mt == 0 {
		return "unknown"
	}
	return strings.ToLower(strings.TrimPrefix(name, "RESPONSE_MESSAGE_TYPE_"))
}

// correlationIDDecimal renders a 16-byte big-endian correlation id as the
// decimal string the edge uses in JSON frames. An absent id is nil.
func correlationIDDecimal(raw []byte) (any, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	if len(raw) != 16 {
		return nil, false
	}
	return new(big.Int).SetBytes(raw).String(), true
}

// CorrelationKeyFromBytes returns the lowercase-hex key used by the transport
// for routing encrypted command acks, or "" unless raw is exactly 16 bytes.
func CorrelationKeyFromBytes(raw []byte) string {
	if len(raw) != 16 {
		return ""
	}
	return hex.EncodeToString(raw)
}
