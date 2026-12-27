package diff

import (
	"testing"

	"github.com/23skdu/terraform_ast/pkg/ast"
	"github.com/stretchr/testify/assert"
)

func TestCompare_CardinalityAndLifecycleBoundaries(t *testing.T) {
	// Resource count boundaries: equal (none), increase (warning), decrease (breaking), to-zero (breaking)
	cases := []struct {
		name         string
		oldCount     string
		newCount     string
		wantBreaking int
		wantWarnings int
	}{
		{"equal_no_diff", "2", "2", 0, 0},
		{"increase_warning", "2", "3", 0, 1},
		{"decrease_breaking", "2", "1", 1, 0},
		{"dynamic_to_zero_breaking", "var.n", "0", 1, 0},
		{"dynamic_to_dynamic_warning", "var.a", "var.b", 0, 1},
	}
	for _, tc := range cases {
		t.Run("resource_count_"+tc.name, func(t *testing.T) {
			oldMod := &ast.ModuleInfo{ManagedResources: map[string]ast.ResourceDef{
				"aws_instance.vm": {Type: "aws_instance", Name: "vm", Count: tc.oldCount},
			}}
			newMod := &ast.ModuleInfo{ManagedResources: map[string]ast.ResourceDef{
				"aws_instance.vm": {Type: "aws_instance", Name: "vm", Count: tc.newCount},
			}}
			rep := Compare(oldMod, newMod, "1.0.0", "1.1.0")
			assert.Equal(t, tc.wantBreaking, rep.TotalBreaking)
			assert.Equal(t, tc.wantWarnings, rep.TotalWarnings)
		})
	}

	// ModuleCall for_each boundaries: equal (none), reordered (warning), widened (warning), shrunk (breaking), dynamic (breaking)
	feCases := []struct {
		name         string
		oldFE        string
		newFE        string
		wantBreaking int
		wantWarnings int
	}{
		{"equal", `toset(["a", "b"])`, `toset(["a", "b"])`, 0, 0},
		{"reordered_warning", `toset(["a", "b"])`, `toset(["b", "a"])`, 0, 1},
		{"widened_warning", `toset(["a", "b"])`, `toset(["a", "b", "c"])`, 0, 1},
		{"shrunk_breaking", `toset(["a", "b"])`, `toset(["a"])`, 1, 0},
		{"dynamic_breaking", `var.set_a`, `var.set_b`, 1, 0},
	}
	for _, tc := range feCases {
		t.Run("module_foreach_"+tc.name, func(t *testing.T) {
			oldMod := &ast.ModuleInfo{ModuleCalls: map[string]ast.ModuleCallDef{
				"sub": {Name: "sub", Source: "./sub", ForEach: tc.oldFE},
			}}
			newMod := &ast.ModuleInfo{ModuleCalls: map[string]ast.ModuleCallDef{
				"sub": {Name: "sub", Source: "./sub", ForEach: tc.newFE},
			}}
			rep := Compare(oldMod, newMod, "1.0.0", "1.1.0")
			assert.Equal(t, tc.wantBreaking, rep.TotalBreaking)
			assert.Equal(t, tc.wantWarnings, rep.TotalWarnings)
		})
	}

	// ignore_changes boundary: equal (none), widened (none), narrowed (warning)
	icCases := []struct {
		name         string
		oldIC        []string
		newIC        []string
		wantWarnings int
	}{
		{"equal", []string{"tags"}, []string{"tags"}, 0},
		{"widened", []string{"tags"}, []string{"tags", "ami"}, 0},
		{"narrowed", []string{"tags", "ami"}, []string{"tags"}, 1},
	}
	for _, tc := range icCases {
		t.Run("ignore_changes_"+tc.name, func(t *testing.T) {
			oldMod := &ast.ModuleInfo{ManagedResources: map[string]ast.ResourceDef{
				"aws_instance.vm": {Type: "aws_instance", Name: "vm", Lifecycle: ast.LifecycleFlags{IgnoreChanges: tc.oldIC}},
			}}
			newMod := &ast.ModuleInfo{ManagedResources: map[string]ast.ResourceDef{
				"aws_instance.vm": {Type: "aws_instance", Name: "vm", Lifecycle: ast.LifecycleFlags{IgnoreChanges: tc.newIC}},
			}}
			rep := Compare(oldMod, newMod, "1.0.0", "1.1.0")
			assert.Equal(t, 0, rep.TotalBreaking)
			assert.Equal(t, tc.wantWarnings, rep.TotalWarnings)
		})
	}
}

func TestCompare_LocalPrefixNoFalseForceNewPromotion(t *testing.T) {
	// local.vpc_extra feeds a ForceNew attribute, local.vpc does NOT — changing local.vpc must remain a WARNING.
	oldMod := &ast.ModuleInfo{
		Locals: map[string]string{
			"vpc":       `"10.0.0.0/16"`,
			"vpc_extra": `"10.1.0.0/16"`,
		},
		ManagedResources: map[string]ast.ResourceDef{
			"aws_vpc.main": {
				Type:       "aws_vpc",
				Name:       "main",
				Attributes: map[string]string{"cidr_block": "local.vpc_extra"},
			},
		},
	}
	newMod := &ast.ModuleInfo{
		Locals: map[string]string{
			"vpc":       `"10.2.0.0/16"`,
			"vpc_extra": `"10.1.0.0/16"`,
		},
		ManagedResources: oldMod.ManagedResources,
	}
	rep := Compare(oldMod, newMod, "1.0.0", "1.1.0")
	assert.Equal(t, 0, rep.TotalBreaking, "prefix-colliding local.vpc must not be promoted to breaking")
	assert.Equal(t, 1, rep.TotalWarnings)
	assert.Equal(t, "WARNINGS_ONLY", rep.Verdict)
	assert.True(t, rep.CanSafelyUpdate)
}
