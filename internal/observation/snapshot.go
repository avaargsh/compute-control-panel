package observation

import "errors"

// Source failures are coarse categories, never upstream error text. Readers
// may wrap these sentinels; the HTTP boundary exposes only a fixed reason code.
var (
	ErrSourceCredentials    = errors.New("observation source credentials unavailable")
	ErrSourceAuthentication = errors.New("observation source authentication failed")
	ErrSourcePermission     = errors.New("observation source read permission denied")
	ErrSourceUnavailable    = errors.New("observation source unavailable")
	ErrSourceInvalid        = errors.New("observation source evidence invalid")
)

// SourceFailureReason returns only the stable public classification; an
// unknown error must not be serialized at a caller-facing boundary.
func SourceFailureReason(err error) string {
	switch {
	case errors.Is(err, ErrSourceCredentials):
		return "SOURCE_CREDENTIALS"
	case errors.Is(err, ErrSourceAuthentication):
		return "SOURCE_AUTHENTICATION"
	case errors.Is(err, ErrSourcePermission):
		return "SOURCE_PERMISSION"
	case errors.Is(err, ErrSourceUnavailable):
		return "SOURCE_UNAVAILABLE"
	case errors.Is(err, ErrSourceInvalid):
		return "SOURCE_INVALID"
	default:
		return ""
	}
}

// Snapshot is an authenticated, scoped batch of infrastructure facts. A
// Reader chooses its data mode from trusted server configuration, never from
// a browser request.
type Snapshot struct {
	DataMode Mode     `json:"data_mode"`
	Items    []Record `json:"items"`
}
