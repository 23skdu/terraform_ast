package blastradius

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/23skdu/terraform_ast/pkg/ast"
	"github.com/23skdu/terraform_ast/pkg/wrapper"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

func TestScanDirectory_NoGoroutineLeak(t *testing.T) {
	defer goleak.VerifyNone(t)

	root := t.TempDir()
	for i := 0; i < 12; i++ {
		envDir := filepath.Join(root, fmt.Sprintf("env-%02d", i))
		require.NoError(t, os.MkdirAll(envDir, 0o750))
		src := fmt.Sprintf(`module "app_%d" {
  source = "../../wrapper"
  region = "us-east-1"
}`, i)
		require.NoError(t, os.WriteFile(filepath.Join(envDir, "main.tf"), []byte(src), 0o600))
	}

	wrapperMod := &ast.ModuleInfo{
		Path:      "wrapper",
		Variables: map[string]ast.VariableDef{"region": {Name: "region", Type: "string"}},
	}
	audit := &wrapper.WrapperCompatibilityReport{CanSafelyUpdate: true}

	rep, err := ScanDirectory(root, "wrapper", wrapperMod, audit)
	require.NoError(t, err)
	require.Equal(t, 12, rep.TotalCallSitesScanned)
}
