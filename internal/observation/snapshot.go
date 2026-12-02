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

// Snapshot is an authenticated, scoped batch of infrastructure facts. A
// Reader chooses its data mode from trusted server configuration, never from
// a browser request.
type Snapshot struct {
	DataMode Mode     `json:"data_mode"`
	Items    []Record `json:"items"`
}
