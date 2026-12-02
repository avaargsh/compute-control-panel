package observation

import (
	"errors"
	"fmt"
	"testing"
)

func TestSourceFailureReasonRedactsWrappedErrors(t *testing.T) {
	for _, tc := range []struct {
		source error
		reason string
	}{
		{ErrSourceCredentials, "SOURCE_CREDENTIALS"},
		{ErrSourceAuthentication, "SOURCE_AUTHENTICATION"},
		{ErrSourcePermission, "SOURCE_PERMISSION"},
		{ErrSourceUnavailable, "SOURCE_UNAVAILABLE"},
		{ErrSourceInvalid, "SOURCE_INVALID"},
		{errors.New("private upstream detail"), ""},
		{nil, ""},
	} {
		err := tc.source
		if err != nil {
			err = fmt.Errorf("private fixture: %w", err)
		}
		if got := SourceFailureReason(err); got != tc.reason {
			t.Fatalf("reason=%q want %q", got, tc.reason)
		}
	}
}
