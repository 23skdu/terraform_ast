package diff

import (
	"context"
	"testing"

	"github.com/23skdu/terraform_ast/pkg/ast"
)

func FuzzCompare(f *testing.F) {
	f.Add("v1.0.0", "v1.1.0", "var_a", "string", "string", true, false, "out_a", "string", "string")
	f.Add("v1.0.0", "v2.0.0", "cluster_name", "string", "list(string)", false, true, "endpoint", "string", "")
	f.Add("v2.0.0", "v1.0.0", "tags", "map(string)", "map(string)", false, false, "arn", "", "")
	f.Add("invalid", "v1.0.0", "foo", "number", "string", true, true, "bar", "bool", "bool")
	f.Add("", "", "", "", "", false, false, "", "", "")

	f.Fuzz(func(t *testing.T, oldVer, newVer, varName, oldVarType, newVarType string, oldVarReq, newVarReq bool, outName, oldOutType, newOutType string) {
		oldMod := &ast.ModuleInfo{
			Path:              "old/module",
			Variables:         make(map[string]ast.VariableDef),
			Outputs:           make(map[string]ast.OutputDef),
			RequiredProviders: make(map[string]ast.ProviderRequirement),
		}
		newMod := &ast.ModuleInfo{
			Path:              "new/module",
			Variables:         make(map[string]ast.VariableDef),
			Outputs:           make(map[string]ast.OutputDef),
			RequiredProviders: make(map[string]ast.ProviderRequirement),
		}

		if varName != "" {
			oldMod.Variables[varName] = ast.VariableDef{
				Name:        varName,
				Type:        oldVarType,
				Required:    oldVarReq,
				Description: "old description",
			}
			newMod.Variables[varName] = ast.VariableDef{
				Name:        varName,
				Type:        newVarType,
				Required:    newVarReq,
				Description: "new description",
			}
		}

		if outName != "" {
			oldMod.Outputs[outName] = ast.OutputDef{
				Name:        outName,
				Description: "old output",
			}
			newMod.Outputs[outName] = ast.OutputDef{
				Name:        outName,
				Description: "new output",
			}
		}

		report := Compare(oldMod, newMod, oldVer, newVer)
		if report == nil {
			t.Fatal("expected non-nil report")
		}

		if report.TotalBreaking != len(report.BreakingChanges) {
			t.Fatalf("breaking count mismatch: %d vs %d", report.TotalBreaking, len(report.BreakingChanges))
		}
		if report.TotalWarnings != len(report.Warnings) {
			t.Fatalf("warnings count mismatch: %d vs %d", report.TotalWarnings, len(report.Warnings))
		}
		if report.TotalNewFeatures != len(report.NewFeatures) {
			t.Fatalf("features count mismatch: %d vs %d", report.TotalNewFeatures, len(report.NewFeatures))
		}

		switch report.Verdict {
		case "SAFE", "WARNINGS_ONLY", "BREAKING_CHANGES", "DOWNGRADE":
		default:
			t.Fatalf("unexpected verdict: %s", report.Verdict)
		}
	})
}

func FuzzCompareStreamContext(f *testing.F) {
	f.Add("v1.0.0", "v2.0.0", "region", "string", "number", true, false)
	f.Add("v1.0.0", "v1.1.0", "tags", "list(string)", "set(string)", false, false)
	f.Add("v2.0.0", "v1.0.0", "name", "string", "string", true, true)
	f.Add("", "", "", "", "", false, false)

	f.Fuzz(func(t *testing.T, oldVer, newVer, varName, oldType, newType string, oldReq, newReq bool) {
		oldMod := &ast.ModuleInfo{Path: "old", Variables: map[string]ast.VariableDef{}}
		newMod := &ast.ModuleInfo{Path: "new", Variables: map[string]ast.VariableDef{}}
		if varName != "" {
			oldMod.Variables[varName] = ast.VariableDef{Name: varName, Type: oldType, Required: oldReq}
			newMod.Variables[varName] = ast.VariableDef{Name: varName, Type: newType, Required: newReq}
		}

		batch := Compare(oldMod, newMod, oldVer, newVer)
		events, streamed := CollectDiff(CompareStreamContext(context.Background(), oldMod, newMod, oldVer, newVer))
		if streamed == nil {
			t.Fatal("expected terminal Done event with non-nil summary report")
		}
		if streamed.TotalBreaking != batch.TotalBreaking ||
			streamed.TotalWarnings != batch.TotalWarnings ||
			streamed.TotalNewFeatures != batch.TotalNewFeatures ||
			streamed.Verdict != batch.Verdict ||
			streamed.CanSafelyUpdate != batch.CanSafelyUpdate ||
			streamed.SafePinVersion != batch.SafePinVersion {
			t.Fatalf("streamed summary %+v diverged from batch Compare %+v", streamed, batch)
		}
		var bCount, wCount, fCount int
		for _, ev := range events {
			switch ev.Kind {
			case DiffStreamBreaking:
				bCount++
			case DiffStreamWarning:
				wCount++
			case DiffStreamFeature:
				fCount++
			}
		}
		if bCount != streamed.TotalBreaking || wCount != streamed.TotalWarnings || fCount != streamed.TotalNewFeatures {
			t.Fatalf("streamed event counts (%d/%d/%d) != totals (%d/%d/%d)",
				bCount, wCount, fCount, streamed.TotalBreaking, streamed.TotalWarnings, streamed.TotalNewFeatures)
		}

		// Pre-cancelled context must close channel without emitting Done.
		cancelCtx, cancel := context.WithCancel(context.Background())
		cancel()
		_, cancelledRep := CollectDiff(CompareStreamContext(cancelCtx, oldMod, newMod, oldVer, newVer))
		if cancelledRep != nil {
			t.Fatal("cancelled stream must not emit terminal Done report")
		}
	})
}
