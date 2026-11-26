package main

import "testing"

func TestBatchCountsNegativeVerificationAsFailure(t *testing.T) {
	for _, r := range []map[string]any{{"icon_applied": false}, {"updated": false}, {"verified": false}} {
		if !operationVerificationFailed(r) {
			t.Fatalf("false batch success: %v", r)
		}
	}
	if operationVerificationFailed(map[string]any{"updated": true, "verified": true}) {
		t.Fatal("verified change rejected")
	}
}
