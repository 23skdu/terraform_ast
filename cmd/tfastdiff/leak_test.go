package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

func TestExecute_NoGoroutineLeak(t *testing.T) {
	defer goleak.VerifyNone(t)

	dir := t.TempDir()
	oldDir := filepath.Join(dir, "old")
	newDir := filepath.Join(dir, "new")
	wrapDir := filepath.Join(dir, "wrap")
	require.NoError(t, os.MkdirAll(oldDir, 0o750))
	require.NoError(t, os.MkdirAll(newDir, 0o750))
	require.NoError(t, os.MkdirAll(wrapDir, 0o750))

	require.NoError(t, os.WriteFile(filepath.Join(oldDir, "main.tf"), []byte(`variable "a" { type = string }`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(newDir, "main.tf"), []byte("variable \"a\" { type = string }\nvariable \"b\" {\n  type    = string\n  default = \"ok\"\n}\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(wrapDir, "main.tf"), []byte(`variable "a" { type = string }
module "child" {
  source = "../old"
  a      = var.a
}`), 0o600))

	var stdout, stderr bytes.Buffer
	assert.Equal(t, 0, Execute([]string{"--old", oldDir, "--new", newDir, "--format", "json"}, &stdout, &stderr))

	stdout.Reset()
	stderr.Reset()
	assert.Equal(t, 0, Execute([]string{"--old", oldDir, "--new", newDir, "--stream"}, &stdout, &stderr))

	stdout.Reset()
	stderr.Reset()
	assert.Equal(t, 0, Execute([]string{"--wrapper", wrapDir, "--upstream", newDir, "--format", "json"}, &stdout, &stderr))
}
