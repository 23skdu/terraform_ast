// Package version holds the single build-stamped semantic version for tfastdiff.
package version

// Version is the semantic version of tfastdiff without a leading "v" prefix.
// Override at link time with:
//
//	-ldflags "-X github.com/23skdu/terraform_ast/internal/version.Version=X.Y.Z"
var Version = "0.10.0"

// String returns the current semantic version string.
func String() string {
	return Version
}
