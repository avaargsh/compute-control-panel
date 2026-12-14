package postgres

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/hostidentity"
)

func TestRestrictedHostObserverRejectsMissingQuery(t *testing.T) {
	binding := hostidentity.Binding{HostID: "host-fixture", ProviderID: "provider-fixture", ClusterScope: "cluster-fixture", NodeUID: "node-fixture", Subject: "subject-fixture"}
	for _, tc := range []struct {
		name  string
		query hostObserverQuery
	}{
		{"nil interface", nil},
		{"nil DB", (*sql.DB)(nil)},
		{"nil Tx", (*sql.Tx)(nil)},
		{"nil Conn", (*sql.Conn)(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("missing observer query panicked: %v", p)
				}
			}()
			got, err := readRestrictedHostHeartbeat(context.Background(), tc.query, "tenant-fixture", binding, time.Minute)
			if !errors.Is(err, ErrHostSessionInvalid) || got != (hostHeartbeatObservation{}) {
				t.Fatalf("missing observer query returned observation=%+v err=%v", got, err)
			}
		})
	}
}
