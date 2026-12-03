package hostidentity

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
)

const hostRevocationCheckpointDomain = "ccp.host-revocation-checkpoint.v1\x00"
const maxHostRevocationCheckpointPayload = len(hostRevocationCheckpointDomain) + 4 + 8*(4+1<<20)

// EncodeHostRevocationCheckpoint returns the exact length-framed canonical
// payload covered by the anchor digest. The digest is not an authentication
// mechanism; signature and monotonicity validation belong to the publisher.
func EncodeHostRevocationCheckpoint(checkpoint HostRevocationCheckpoint) ([]byte, error) {
	der, digest, err := canonicalHostRevocationBundle(checkpoint.DER)
	if err != nil || checkpoint.Anchor.Revision <= 0 || checkpoint.Anchor.Digest != digest {
		return nil, ErrHostCredential
	}
	payload := append([]byte(nil), hostRevocationCheckpointDomain...)
	payload = binary.BigEndian.AppendUint32(payload, uint32(len(der)))
	for _, raw := range der {
		payload = binary.BigEndian.AppendUint32(payload, uint32(len(raw)))
		payload = append(payload, raw...)
	}
	return payload, nil
}

// DecodeHostRevocationCheckpoint validates storage framing, canonical issuer
// order and the exact digest without requiring the historical CRLs to be
// current. It does not establish the anchor's provenance.
func DecodeHostRevocationCheckpoint(anchor HostRevocationCheckpointAnchor, payload []byte) (HostRevocationCheckpoint, error) {
	var zero HostRevocationCheckpoint
	if anchor.Revision <= 0 || len(payload) > maxHostRevocationCheckpointPayload ||
		len(payload) < len(hostRevocationCheckpointDomain)+4 ||
		!bytes.HasPrefix(payload, []byte(hostRevocationCheckpointDomain)) || sha256.Sum256(payload) != anchor.Digest {
		return zero, ErrHostCredential
	}
	remaining := payload[len(hostRevocationCheckpointDomain):]
	count := binary.BigEndian.Uint32(remaining[:4])
	remaining = remaining[4:]
	if count == 0 || count > 8 {
		return zero, ErrHostCredential
	}
	der := make([][]byte, 0, count)
	for i := uint32(0); i < count; i++ {
		if len(remaining) < 4 {
			return zero, ErrHostCredential
		}
		size := binary.BigEndian.Uint32(remaining[:4])
		remaining = remaining[4:]
		if size == 0 || size > 1<<20 || uint64(size) > uint64(len(remaining)) {
			return zero, ErrHostCredential
		}
		der = append(der, append([]byte(nil), remaining[:int(size)]...))
		remaining = remaining[int(size):]
	}
	if len(remaining) != 0 {
		return zero, ErrHostCredential
	}
	checkpoint := HostRevocationCheckpoint{Anchor: anchor, DER: der}
	canonical, err := EncodeHostRevocationCheckpoint(checkpoint)
	if err != nil || !bytes.Equal(canonical, payload) {
		return zero, ErrHostCredential
	}
	return checkpoint, nil
}
