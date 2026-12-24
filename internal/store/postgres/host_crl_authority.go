package postgres

import (
	"context"
	"database/sql"
	"math"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

// HostCRLReader exposes only committed reads and must use a dedicated
// execute-only runtime reader connection, not the publisher credential.
type HostCRLReader struct {
	db *sql.DB
}

var _ hostidentity.HostRevocationCheckpointReader = (*HostCRLReader)(nil)

func NewHostCRLReader(db *sql.DB) (*HostCRLReader, error) {
	if db == nil {
		return nil, hostidentity.ErrHostRevocationCheckpointAuthority
	}
	return &HostCRLReader{db: db}, nil
}

func (r *HostCRLReader) Load(ctx context.Context) (hostidentity.HostRevocationCheckpoint, error) {
	if r == nil {
		return hostidentity.HostRevocationCheckpoint{}, hostidentity.ErrHostRevocationCheckpointAuthority
	}
	return loadHostCRLCheckpoint(ctx, r.db)
}

// HostCRLAuthority is an unmounted candidate adapter for a dedicated,
// trusted publisher connection. PostgreSQL protects the transaction and
// payload digest, not the signature/monotonic CRL policy or whole-store rollback.
type HostCRLAuthority struct {
	db *sql.DB
}

var _ hostidentity.HostRevocationCheckpointAuthority = (*HostCRLAuthority)(nil)

func NewHostCRLAuthority(db *sql.DB) (*HostCRLAuthority, error) {
	if db == nil {
		return nil, hostidentity.ErrHostRevocationCheckpointAuthority
	}
	return &HostCRLAuthority{db: db}, nil
}

func (a *HostCRLAuthority) Load(ctx context.Context) (hostidentity.HostRevocationCheckpoint, error) {
	if a == nil {
		return hostidentity.HostRevocationCheckpoint{}, hostidentity.ErrHostRevocationCheckpointAuthority
	}
	return loadHostCRLCheckpoint(ctx, a.db)
}

func loadHostCRLCheckpoint(ctx context.Context, db *sql.DB) (hostidentity.HostRevocationCheckpoint, error) {
	var zero hostidentity.HostRevocationCheckpoint
	if db == nil || ctx == nil || ctx.Err() != nil {
		return zero, hostidentity.ErrHostRevocationCheckpointAuthority
	}
	var anchor hostidentity.HostRevocationCheckpointAnchor
	var digest, payload []byte
	err := db.QueryRowContext(ctx, "SELECT revision,digest,payload FROM ccp_host_crl.load_checkpoint()").Scan(&anchor.Revision, &digest, &payload)
	if err != nil || len(digest) != len(anchor.Digest) || ctx.Err() != nil {
		return zero, hostidentity.ErrHostRevocationCheckpointAuthority
	}
	copy(anchor.Digest[:], digest)
	checkpoint, err := hostidentity.DecodeHostRevocationCheckpoint(anchor, payload)
	if err != nil {
		return zero, hostidentity.ErrHostRevocationCheckpointAuthority
	}
	return checkpoint, nil
}

// CompareAndSwap returns success only after COMMIT succeeds with local WAL
// flush enabled. An ambiguous COMMIT is an error, never a confirmed update.
// A database administrator or restored database can still roll back the
// entire authority; an independent trusted anchor remains necessary.
func (a *HostCRLAuthority) CompareAndSwap(ctx context.Context, expected hostidentity.HostRevocationCheckpointAnchor, next hostidentity.HostRevocationCheckpoint) (bool, error) {
	deny := func() (bool, error) { return false, hostidentity.ErrHostRevocationCheckpointAuthority }
	if a == nil || a.db == nil || ctx == nil || ctx.Err() != nil || expected.Revision <= 0 ||
		expected.Revision == math.MaxInt64 || next.Anchor.Revision != expected.Revision+1 || next.Anchor.Digest == expected.Digest {
		return deny()
	}
	payload, err := hostidentity.EncodeHostRevocationCheckpoint(next)
	if err != nil {
		return deny()
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return deny()
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL synchronous_commit = on"); err != nil {
		return deny()
	}
	var applied bool
	if err := tx.QueryRowContext(ctx, "SELECT ccp_host_crl.compare_and_swap($1,$2,$3,$4,$5)",
		expected.Revision, expected.Digest[:], next.Anchor.Revision, next.Anchor.Digest[:], payload).Scan(&applied); err != nil {
		return deny()
	}
	if !applied {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return deny()
	}
	return true, nil
}
