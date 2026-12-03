package contextfabric

import (
	"context"
	"sync/atomic"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

type modelUsageMeterKey struct{}

type modelUsageMeter struct{ tokens atomic.Int64 }

// WithModelUsageMeter installs a meter of the model tokens the service spends
// under ctx. The returned func gives the tokens metered so far.
func WithModelUsageMeter(ctx context.Context) (context.Context, func() int64) {
	meter := &modelUsageMeter{}
	return context.WithValue(ctx, modelUsageMeterKey{}, meter), meter.tokens.Load
}

// meterModelUsage adds a receipt's tokens to ctx's meter. A caller-supplied
// synthesis is the caller's own model call, not the service's spend.
func meterModelUsage(ctx context.Context, receipt ModelExecutionReceipt) {
	meter, _ := ctx.Value(modelUsageMeterKey{}).(*modelUsageMeter)
	if meter == nil || receipt.Provider == contractsv1.ContextFabricClientSuppliedProvider {
		return
	}
	tokens := int64(receipt.Usage.TotalTokens)
	if tokens == 0 {
		tokens = int64(receipt.Usage.InputTokens) + int64(receipt.Usage.OutputTokens)
	}
	if tokens > 0 {
		meter.tokens.Add(tokens)
	}
}
