package delivery

import (
	"errors"
	"testing"
)

func TestSafeMutateErrorFields_RedactsRawError(t *testing.T) {
	marker := "customer/production/database"
	fields := safeMutateErrorFields(errors.New(marker))
	if len(fields) != 1 || fields[0].Key != "error.category" || fields[0].String != "operation_failed" {
		t.Fatalf("safe mutate error fields = %+v, want one fixed category", fields)
	}
}
