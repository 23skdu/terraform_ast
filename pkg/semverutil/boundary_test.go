package semverutil

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseConstraintRange_Boundaries(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		wantMin  string
		wantMax  string
		wantExcl []string
	}{
		{"gte_and_lt", ">= 1.2.0, < 2.0.0", "1.2.0", "2.0.0", nil},
		{"gt_and_lte", "> 1.2.0, <= 1.9.5", "1.2.0", "1.9.5", nil},
		{"pessimistic_two_part", "~> 3.4", "3.4", "4.0.0", nil},
		{"pessimistic_three_part", "~> 3.4.5", "3.4.5", "3.5.0", nil},
		{"pessimistic_zero_major_two_part", "~> 0.4", "0.4", "1.0.0", nil},
		{"pessimistic_zero_major_three_part", "~> 0.4.2", "0.4.2", "0.5.0", nil},
		{"exact_equals", "= 5.1.0", "5.1.0", "5.1.0", nil},
		{"bare_exact_version", "5.1.0", "5.1.0", "5.1.0", nil},
		{"exclusions_and_empty_clause", ">= 1.0.0, , != 1.2.0, != 1.3.0, < 2.0.0", "1.0.0", "2.0.0", []string{"1.2.0", "1.3.0"}},
		{"empty_constraint", "   ", "", "", nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseConstraintRange(tc.input)
			assert.Equal(t, tc.wantMin, got.MinVersion)
			assert.Equal(t, tc.wantMax, got.MaxVersion)
			assert.Equal(t, tc.wantExcl, got.Excluded)
		})
	}
}

func TestDetermineBumpType_Boundaries(t *testing.T) {
	cases := []struct {
		oldVer string
		newVer string
		want   BumpType
	}{
		{"", "1.0.0", BumpUnknown},
		{"1.0.0", "", BumpUnknown},
		{"not-semver", "1.0.0", BumpInvalid},
		{"1.0.0", "not-semver", BumpInvalid},
		{"v1.2.3", "1.2.3", BumpIdentical},
		{"v1.2.3", "v1.2.4", BumpPatch},
		{"v1.2.3", "v1.3.0", BumpMinor},
		{"v1.2.3", "v2.0.0", BumpMajor},
		{"v0.1.0", "v0.2.0", BumpMinor},
		{"v2.0.0", "v1.9.9", BumpDowngrade},
		{"v1.0.0-alpha.1", "v1.0.0", BumpPatch},
		{"v1.0.0", "v1.0.0-rc.1", BumpDowngrade},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, DetermineBumpType(tc.oldVer, tc.newVer), "%s -> %s", tc.oldVer, tc.newVer)
	}
}
