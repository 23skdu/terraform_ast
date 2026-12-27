package policy

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEvaluate_DecisionBoundaryMatrix(t *testing.T) {
	cases := []struct {
		name      string
		pol       *Policy
		in        Input
		wantRules []string
	}{
		{"nil_policy_never_blocks", nil, Input{BreakingChanges: 5, Warnings: 5, IsDowngrade: true, BumpType: "MAJOR"}, nil},
		{"breaking_zero_allowed", &Policy{BlockBreaking: true}, Input{BreakingChanges: 0}, nil},
		{"breaking_one_blocked", &Policy{BlockBreaking: true}, Input{BreakingChanges: 1}, []string{"block_breaking"}},
		{"warning_zero_allowed", &Policy{BlockWarnings: true}, Input{Warnings: 0}, nil},
		{"warning_one_blocked", &Policy{BlockWarnings: true}, Input{Warnings: 1}, []string{"block_warnings"}},
		{"downgrade_false_allowed", &Policy{BlockDowngrades: true}, Input{IsDowngrade: false}, nil},
		{"downgrade_true_blocked", &Policy{BlockDowngrades: true}, Input{IsDowngrade: true}, []string{"block_downgrades"}},
		{"max_patch_allows_identical", &Policy{MaxBump: "PATCH"}, Input{BumpType: "IDENTICAL"}, nil},
		{"max_patch_allows_unknown", &Policy{MaxBump: "PATCH"}, Input{BumpType: "UNKNOWN"}, nil},
		{"max_patch_allows_empty", &Policy{MaxBump: "PATCH"}, Input{BumpType: ""}, nil},
		{"max_patch_allows_patch", &Policy{MaxBump: "PATCH"}, Input{BumpType: "PATCH"}, nil},
		{"max_patch_blocks_minor", &Policy{MaxBump: "PATCH"}, Input{BumpType: "MINOR"}, []string{"max_bump"}},
		{"max_patch_blocks_major", &Policy{MaxBump: "PATCH"}, Input{BumpType: "MAJOR"}, []string{"max_bump"}},
		{"max_patch_blocks_invalid", &Policy{MaxBump: "PATCH"}, Input{BumpType: "INVALID"}, []string{"max_bump"}},
		{"max_minor_allows_patch", &Policy{MaxBump: "MINOR"}, Input{BumpType: "PATCH"}, nil},
		{"max_minor_allows_minor", &Policy{MaxBump: "MINOR"}, Input{BumpType: "MINOR"}, nil},
		{"max_minor_blocks_major", &Policy{MaxBump: "MINOR"}, Input{BumpType: "MAJOR"}, []string{"max_bump"}},
		{"max_major_allows_major", &Policy{MaxBump: "MAJOR"}, Input{BumpType: "MAJOR"}, nil},
		{"max_major_blocks_downgrade", &Policy{MaxBump: "MAJOR"}, Input{BumpType: "DOWNGRADE"}, []string{"max_bump"}},
		{
			"all_rules_accumulate_deterministically",
			&Policy{BlockBreaking: true, BlockWarnings: true, BlockDowngrades: true, MaxBump: "PATCH"},
			Input{BreakingChanges: 2, Warnings: 3, IsDowngrade: true, BumpType: "MAJOR"},
			[]string{"block_breaking", "block_warnings", "block_downgrades", "max_bump"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			viols := Evaluate(tc.pol, tc.in)
			var gotRules []string
			for _, v := range viols {
				gotRules = append(gotRules, v.Rule)
			}
			assert.Equal(t, tc.wantRules, gotRules)
		})
	}
}
