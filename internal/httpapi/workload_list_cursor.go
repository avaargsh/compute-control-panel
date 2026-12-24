package httpapi

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/avaargsh/compute-control-panel/internal/identity"
)

const (
	workloadListCursorPrefix = "v1."
	workloadListCursorTTL    = 15 * time.Minute
)

var errWorkloadListCursor = errors.New("invalid workload list cursor")

type workloadListPosition struct {
	CreatedAt  time.Time
	WorkloadID string
}

type workloadListCursorPayload struct {
	Position workloadListPosition
	IssuedAt int64
}

type workloadListCursorCodec struct {
	aead cipher.AEAD
}

// The deployment must supply a dedicated, randomly generated 256-bit key.
// A cursor conveys a position, never permission to read a Workload.
func newWorkloadListCursorCodec(key []byte) (*workloadListCursorCodec, error) {
	if len(key) != 32 {
		return nil, errWorkloadListCursor
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errWorkloadListCursor
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errWorkloadListCursor
	}
	return &workloadListCursorCodec{aead: aead}, nil
}

func validWorkloadListCursorID(value string) bool {
	return value != "" && len(value) <= 2048 && utf8.ValidString(value) && strings.TrimSpace(value) == value &&
		strings.IndexFunc(value, unicode.IsControl) == -1
}

// Bind the encrypted position to the current authenticated identity and
// complete project grant set, independent of directory ordering/duplicates.
func workloadListCursorAAD(p identity.WorkloadPrincipal) ([]byte, error) {
	if !validWorkloadListCursorID(p.TenantID) || !validWorkloadListCursorID(p.Subject) || !validWorkloadListCursorID(p.Service) || len(p.ProjectIDs) == 0 {
		return nil, errWorkloadListCursor
	}
	projects := append([]string(nil), p.ProjectIDs...)
	sort.Strings(projects)
	unique := projects[:0]
	for _, project := range projects {
		if !validWorkloadListCursorID(project) {
			return nil, errWorkloadListCursor
		}
		if len(unique) == 0 || unique[len(unique)-1] != project {
			unique = append(unique, project)
		}
	}
	p.ProjectIDs = unique
	encoded, err := json.Marshal(p)
	if err != nil {
		return nil, errWorkloadListCursor
	}
	return append([]byte("ccp/workloads/list/v1\x00"), encoded...), nil
}

func validWorkloadListPosition(position workloadListPosition, now time.Time) bool {
	return !now.IsZero() && !position.CreatedAt.IsZero() && !position.CreatedAt.After(now) &&
		validWorkloadListCursorID(position.WorkloadID) && len(position.WorkloadID) <= 256
}

func (c *workloadListCursorCodec) encode(p identity.WorkloadPrincipal, position workloadListPosition, now time.Time) (string, error) {
	if c == nil || c.aead == nil || !validWorkloadListPosition(position, now) {
		return "", errWorkloadListCursor
	}
	aad, err := workloadListCursorAAD(p)
	if err != nil {
		return "", err
	}
	position.CreatedAt = position.CreatedAt.UTC()
	payload, err := json.Marshal(workloadListCursorPayload{Position: position, IssuedAt: now.Unix()})
	if err != nil {
		return "", errWorkloadListCursor
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", errWorkloadListCursor
	}
	token := workloadListCursorPrefix + base64.RawURLEncoding.EncodeToString(c.aead.Seal(nonce, nonce, payload, aad))
	if len(token) > maxWorkloadListCursorBytes {
		return "", errWorkloadListCursor
	}
	return token, nil
}

func (c *workloadListCursorCodec) decode(p identity.WorkloadPrincipal, token string, now time.Time) (workloadListPosition, error) {
	if c == nil || c.aead == nil || now.IsZero() || len(token) > maxWorkloadListCursorBytes || !strings.HasPrefix(token, workloadListCursorPrefix) {
		return workloadListPosition{}, errWorkloadListCursor
	}
	aad, err := workloadListCursorAAD(p)
	if err != nil {
		return workloadListPosition{}, err
	}
	encoded := strings.TrimPrefix(token, workloadListCursorPrefix)
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || base64.RawURLEncoding.EncodeToString(raw) != encoded || len(raw) < c.aead.NonceSize()+c.aead.Overhead() {
		return workloadListPosition{}, errWorkloadListCursor
	}
	n := c.aead.NonceSize()
	plaintext, err := c.aead.Open(nil, raw[:n], raw[n:], aad)
	if err != nil {
		return workloadListPosition{}, errWorkloadListCursor
	}
	var payload workloadListCursorPayload
	if json.Unmarshal(plaintext, &payload) != nil || !validWorkloadListPosition(payload.Position, now) {
		return workloadListPosition{}, errWorkloadListCursor
	}
	issued := time.Unix(payload.IssuedAt, 0)
	if now.Before(issued) || !now.Before(issued.Add(workloadListCursorTTL)) {
		return workloadListPosition{}, errWorkloadListCursor
	}
	return payload.Position, nil
}
