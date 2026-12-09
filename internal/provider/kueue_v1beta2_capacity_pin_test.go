package provider

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/avaargsh/compute-control-panel/internal/operation"
)

type capacityPinFixtureReader struct {
	pin       KueueCreatePin
	found     bool
	err       error
	reads     int
	cancel    context.CancelFunc
	namespace string
	req       Request
}

func (r *capacityPinFixtureReader) GetCreatePinContext(ctx context.Context, namespace string, req Request) (KueueCreatePin, bool, error) {
	r.reads++
	r.namespace, r.req = namespace, req
	if r.cancel != nil {
		r.cancel()
	}
	return r.pin, r.found, r.err
}

func pinnedCapacityFixture(t *testing.T) (KueueV1Beta2QueueBindingCandidate, KueueCapacityByteMapping, Request, KueueCreatePin) {
	t.Helper()
	s := quotaBytesFixture(t)
	j := s.Binding.Job
	req := Request{OperationID: "create-a", TenantID: j.TenantID, WorkloadID: j.WorkloadID,
		ProviderID: "provider-a", IdempotencyKey: "idem-a", RequestDigest: "sha256:" + strings.Repeat("a", 64),
		DesiredGeneration: j.DesiredGeneration, Kind: operation.Create}
	pin := KueueCreatePin{Namespace: j.Job.Namespace, Name: j.Job.Name, UID: j.Job.UID, Request: req}
	return s, quotaBytesFixtureMapping(), req, pin
}

func TestPinnedKueueCapacityReservation(t *testing.T) {
	s, m, req, pin := pinnedCapacityFixture(t)
	ctx := context.Background()
	reader := &capacityPinFixtureReader{pin: pin, found: true}
	first, err := AdvancePinnedKueueCapacityReservation(ctx, reader, pin.Namespace, req, KueuePinnedCapacityReservation{}, s, m, 1)
	if err != nil || first.CreatePin != pin || first.Reservation.ReservedBytes != 24<<30 || reader.reads != 1 ||
		reader.namespace != pin.Namespace || reader.req != req {
		t.Fatalf("initial reservation: %+v reads=%d err=%v", first, reader.reads, err)
	}
	// A new connection/reader resolves the same immutable CREATE identity.
	reader = &capacityPinFixtureReader{pin: pin, found: true}
	got, err := AdvancePinnedKueueCapacityReservation(ctx, reader, pin.Namespace, req, first, s, m, 1)
	if err != nil || got != first || reader.reads != 1 {
		t.Fatalf("replay: %+v reads=%d err=%v", got, reader.reads, err)
	}
	changed := s
	changed.Binding.Job.KueueWorkload.ResourceVersion = "later"
	got, err = AdvancePinnedKueueCapacityReservation(ctx, reader, pin.Namespace, req, first, changed, m, 2)
	if err != nil || got.CreatePin != pin || got.Reservation.ReadSequence != 2 || got.Reservation.ReservedBytes != first.Reservation.ReservedBytes {
		t.Fatalf("new read: %+v %v", got, err)
	}
}

func TestPinnedKueueCapacityReservationFailsClosed(t *testing.T) {
	s, m, req, pin := pinnedCapacityFixture(t)
	first, err := AdvancePinnedKueueCapacityReservation(context.Background(), &capacityPinFixtureReader{pin: pin, found: true}, pin.Namespace, req, KueuePinnedCapacityReservation{}, s, m, 1)
	if err != nil {
		t.Fatal(err)
	}
	dbError := errors.New("binding store unavailable")
	for _, r := range []*capacityPinFixtureReader{{found: false}, {err: dbError}} {
		var zero KueuePinnedCapacityReservation
		if got, err := AdvancePinnedKueueCapacityReservation(context.Background(), r, pin.Namespace, req, zero, s, m, 1); err == nil || got != zero {
			t.Fatalf("unavailable pin opened reservation: %+v err=%v", got, err)
		}
	}
	for _, malformed := range []Request{
		{Kind: operation.Delete},
		{Kind: operation.Create},
	} {
		r := &capacityPinFixtureReader{pin: pin, found: true}
		if got, err := AdvancePinnedKueueCapacityReservation(context.Background(), r, pin.Namespace, malformed, first, s, m, 2); err == nil || got != first || r.reads != 0 {
			t.Fatalf("malformed request reached pin lookup: %+v err=%v reads=%d", got, err, r.reads)
		}
	}
	for _, tc := range []struct {
		name string
		edit func(*capacityPinFixtureReader, *string, *Request, *KueuePinnedCapacityReservation, *KueueV1Beta2QueueBindingCandidate, *uint64)
	}{
		{"missing pin", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			r.found = false
		}},
		{"database error", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			r.err = dbError
		}},
		{"namespace", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			*n = "different"
		}},
		{"pin namespace", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			r.pin.Namespace = "different"
		}},
		{"pin UID", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			r.pin.UID = "successor"
		}},
		{"pin name", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			r.pin.Name = "other"
		}},
		{"other tenant", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			q.TenantID = "other"
		}},
		{"other provider", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			q.ProviderID = "other"
		}},
		{"other operation", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			q.OperationID = "other"
		}},
		{"other request digest", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			q.RequestDigest = "sha256:" + strings.Repeat("b", 64)
		}},
		{"other idempotency key", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			q.IdempotencyKey = "different"
		}},
		{"other generation", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			q.DesiredGeneration++
		}},
		{"source successor", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			s.Binding.Job.Job.UID = "successor"
			s.Binding.Job.KueueOwnerJobUID = "successor"
			s.Binding.Job.PodOwnerJobUID = "successor"
		}},
		{"source different generation", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			s.Binding.Job.DesiredGeneration++
			s.Binding.Job.JobDesiredGeneration++
		}},
		{"corrupted predecessor pin", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			p.CreatePin.Request.ProviderID = "other"
		}},
		{"empty predecessor reservation", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			p.Reservation = KueueCapacityReservationCandidate{}
		}},
		{"forged predecessor charge", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			p.Reservation.ReservedBytes++
		}},
		{"overflow sequence", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			*v = math.MaxInt64 + 1
		}},
		{"overflow predecessor sequence", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			p.Reservation.ReadSequence = math.MaxInt64 + 1
		}},
		{"unknown admission", func(r *capacityPinFixtureReader, n *string, q *Request, p *KueuePinnedCapacityReservation, s *KueueV1Beta2QueueBindingCandidate, v *uint64) {
			s.Binding.Job = relistUnknownEvidence()
			s.Binding.Stage = KueueUnproven
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &capacityPinFixtureReader{pin: pin, found: true}
			n, q, p, data, seq := pin.Namespace, req, first, s, uint64(2)
			tc.edit(r, &n, &q, &p, &data, &seq)
			got, err := AdvancePinnedKueueCapacityReservation(context.Background(), r, n, q, p, data, m, seq)
			if err == nil || got != p {
				t.Fatalf("invalid input replaced predecessor: %+v err=%v", got, err)
			}
			if r.err != nil && !errors.Is(err, r.err) {
				t.Fatalf("db error lost: %v", err)
			}
		})
	}
	for _, beforeRead := range []bool{true, false} {
		ctx, cancel := context.WithCancel(context.Background())
		reader := &capacityPinFixtureReader{pin: pin, found: true, cancel: cancel}
		if beforeRead {
			cancel()
		}
		got, err := AdvancePinnedKueueCapacityReservation(ctx, reader, pin.Namespace, req, first, s, m, 2)
		cancel()
		if !errors.Is(err, context.Canceled) || got != first || (beforeRead && reader.reads != 0) {
			t.Fatalf("canceled read: %+v err=%v reads=%d", got, err, reader.reads)
		}
	}
}
