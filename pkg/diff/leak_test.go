package diff

import (
	"context"
	"fmt"
	"testing"

	"github.com/23skdu/terraform_ast/pkg/ast"
	"go.uber.org/goleak"
)

func TestCompareStreamContext_NoGoroutineLeak(t *testing.T) {
	defer goleak.VerifyNone(t)

	oldMod := &ast.ModuleInfo{Path: "old", Variables: make(map[string]ast.VariableDef, 200)}
	newMod := &ast.ModuleInfo{Path: "new", Variables: make(map[string]ast.VariableDef, 200)}
	for i := 0; i < 200; i++ {
		oldMod.Variables[fmt.Sprintf("removed_%d", i)] = ast.VariableDef{Name: fmt.Sprintf("removed_%d", i), Type: "string"}
		newMod.Variables[fmt.Sprintf("added_%d", i)] = ast.VariableDef{Name: fmt.Sprintf("added_%d", i), Type: "string", Required: true}
	}

	// 1. Full drain completes cleanly.
	_, report := CollectDiff(CompareStreamContext(context.Background(), oldMod, newMod, "1.0.0", "2.0.0"))
	if report == nil || report.TotalBreaking == 0 {
		t.Fatalf("expected breaking report, got %+v", report)
	}

	// 2. Early cancellation after reading 1 event must not leak producer goroutine.
	ctx, cancel := context.WithCancel(context.Background())
	ch := CompareStreamContext(ctx, oldMod, newMod, "1.0.0", "2.0.0")
	<-ch
	cancel()
	for range ch {
	}

	// 3. Pre-cancelled context must exit immediately without leaking.
	preCtx, preCancel := context.WithCancel(context.Background())
	preCancel()
	for range CompareStreamContext(preCtx, oldMod, newMod, "1.0.0", "2.0.0") {
	}
}
