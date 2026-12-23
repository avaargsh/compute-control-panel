package httpapi

import "context"

type workloadAuthorizationCorrelationKey struct{}

// WorkloadAuthorizationCorrelation returns the existing tenant- and operation-
// scoped CCP idempotency identity supplied to the authorizer for this request.
// It is only a recovery correlation, not a Guard operation ID, a Permit, an
// ActionHash, or proof of authorization. The authorizer must independently
// bind the authenticated principal, request digest and current authority.
func WorkloadAuthorizationCorrelation(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	value, ok := ctx.Value(workloadAuthorizationCorrelationKey{}).(string)
	return value, ok && value != ""
}

func withWorkloadAuthorizationCorrelation(ctx context.Context, operationKey string) context.Context {
	return context.WithValue(ctx, workloadAuthorizationCorrelationKey{}, operationKey)
}
