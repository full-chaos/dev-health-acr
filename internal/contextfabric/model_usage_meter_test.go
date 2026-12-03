package contextfabric

import (
	"context"
	"errors"
	"testing"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

type failingReceiptSink struct{}

func (failingReceiptSink) RecordModelExecution(context.Context, storage.Principal, ModelExecutionReceipt) error {
	return errors.New("sink down")
}

func TestRecordModelReceiptMetersSpentTokens(t *testing.T) {
	principal := storage.Principal{OrgID: "org_1"}
	withUsage := func(outcome string, usage ModelUsage) ModelExecutionReceipt {
		receipt := planReadsReceipt(outcome)
		receipt.Usage = usage
		return receipt
	}
	invalid := withUsage("success", ModelUsage{TotalTokens: 7})
	invalid.InputDigest = "short"
	clientSupplied := withUsage("success", ModelUsage{TotalTokens: 1000})
	clientSupplied.Provider = contractsv1.ContextFabricClientSuppliedProvider
	for _, tc := range []struct {
		name    string
		receipt ModelExecutionReceipt
		sink    ModelReceiptSink
		want    int64
	}{
		{"failed outcome, no sink", withUsage("unavailable", ModelUsage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15}), nil, 15},
		{"sink fails", withUsage("success", ModelUsage{TotalTokens: 40}), failingReceiptSink{}, 40},
		{"total unset", withUsage("cancelled", ModelUsage{InputTokens: 30, OutputTokens: 12}), &recordingReceipts{}, 42},
		{"invalid receipt", invalid, nil, 7},
		{"caller's own model", clientSupplied, nil, 0},
		{"no call", ModelExecutionReceipt{Usage: ModelUsage{TotalTokens: 9}}, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, spent := WithModelUsageMeter(context.Background())
			_ = recordModelReceipt(ctx, principal, tc.sink, tc.receipt)
			if got := spent(); got != tc.want {
				t.Fatalf("metered %d, want %d", got, tc.want)
			}
		})
	}

	ctx, spent := WithModelUsageMeter(context.Background())
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_ = recordModelReceipt(canceled, principal, nil, withUsage("cancelled", ModelUsage{TotalTokens: 3}))
	_ = recordModelReceipt(ctx, principal, nil, withUsage("success", ModelUsage{TotalTokens: 4}))
	if got := spent(); got != 7 {
		t.Fatalf("metered %d over a canceled caller and a later call, want 7", got)
	}
	if err := recordModelReceipt(context.Background(), principal, nil, withUsage("success", ModelUsage{TotalTokens: 5})); err != nil {
		t.Fatalf("receipt with no meter = %v", err)
	}
}
