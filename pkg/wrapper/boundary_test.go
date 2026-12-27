package wrapper

import (
	"testing"

	"github.com/23skdu/terraform_ast/pkg/ast"
	"github.com/stretchr/testify/assert"
)

func boolPtr(b bool) *bool { return &b }

func TestAnalyzeWrapper_NullabilityTruthTable(t *testing.T) {
	// In Terraform, nullable defaults to true when omitted (nil).
	// Breaking VariableNullability must fire iff wrapper allows null (nil or true) and upstream rejects null (false).
	states := []struct {
		name string
		val  *bool
	}{
		{"nil", nil},
		{"true", boolPtr(true)},
		{"false", boolPtr(false)},
	}

	for _, ws := range states {
		for _, us := range states {
			t.Run("wrap_"+ws.name+"_up_"+us.name, func(t *testing.T) {
				wrapMod := &ast.ModuleInfo{
					ModuleCalls: map[string]ast.ModuleCallDef{
						"m": {Name: "m", Source: "./up", PassedInputs: []string{"x"}},
					},
					Variables: map[string]ast.VariableDef{
						"x": {Name: "x", Type: "string", Nullable: ws.val},
					},
				}
				upMod := &ast.ModuleInfo{
					Variables: map[string]ast.VariableDef{
						"x": {Name: "x", Type: "string", Nullable: us.val},
					},
				}
				rep := AnalyzeWrapper(wrapMod, upMod, nil, "1.0.0", "", nil)
				wantBreaking := (ws.val == nil || *ws.val) && (us.val != nil && !*us.val)
				var hasNullIssue bool
				for _, iss := range rep.Issues {
					if iss.Category == "VariableNullability" {
						hasNullIssue = true
					}
				}
				assert.Equal(t, wantBreaking, hasNullIssue)
				assert.Equal(t, !wantBreaking, rep.CanSafelyUpdate)
			})
		}
	}
}

func TestAnalyzeWrapper_UpstreamFoldingBoundaries(t *testing.T) {
	wrapMod := &ast.ModuleInfo{
		ModuleCalls: map[string]ast.ModuleCallDef{
			"m": {Name: "m", Source: "./up", PassedInputs: []string{"a"}},
		},
		Variables: map[string]ast.VariableDef{"a": {Name: "a", Type: "string"}},
	}
	pinnedUp := &ast.ModuleInfo{
		Variables: map[string]ast.VariableDef{
			"a":       {Name: "a", Type: "string"},
			"removed": {Name: "removed", Type: "string"},
		},
	}
	targetUp := &ast.ModuleInfo{
		Variables: map[string]ast.VariableDef{
			"a": {Name: "a", Type: "string"},
		},
	}

	// Wrapper itself has 0 issues, but upstream removed a variable -> TotalBreaking == 1, CanSafelyUpdate == false.
	rep := AnalyzeWrapper(wrapMod, targetUp, pinnedUp, "2.0.0", "1.0.0", nil)
	assert.False(t, rep.CanSafelyUpdate)
	assert.Equal(t, 1, rep.TotalBreaking)
	assert.Equal(t, 1, rep.UpstreamBreaking)
	assert.Equal(t, "1.0.0", rep.SafePinVersion)

	// Wrapper safe + upstream downgrade -> CanSafelyUpdate == false even with 0 breaking issues.
	downRep := AnalyzeWrapper(wrapMod, pinnedUp, pinnedUp, "1.0.0", "2.0.0", nil)
	assert.False(t, downRep.CanSafelyUpdate)
	assert.Equal(t, "2.0.0", downRep.SafePinVersion)
}
