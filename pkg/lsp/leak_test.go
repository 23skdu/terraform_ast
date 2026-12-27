package lsp

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

func TestServerServe_NoGoroutineLeak(t *testing.T) {
	defer goleak.VerifyNone(t)

	dir := t.TempDir()
	tfPath := filepath.Join(dir, "main.tf")
	require.NoError(t, os.WriteFile(tfPath, []byte(`variable "region" { type = string }`), 0o600))
	uri := "file://" + tfPath

	frame := func(payload string) string {
		return fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(payload), payload)
	}

	var input bytes.Buffer
	input.WriteString(frame(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	input.WriteString(frame(fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":%q,"text":"variable \"x\" { type = string }"}}}`, uri)))
	input.WriteString(frame(fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":%q},"contentChanges":[{"text":"variable \"y\" { type = number }"}]}}`, uri)))
	input.WriteString(frame(fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didClose","params":{"textDocument":{"uri":%q}}}`, uri)))
	input.WriteString(frame(`{"jsonrpc":"2.0","id":2,"method":"shutdown"}`))
	input.WriteString(frame(`{"jsonrpc":"2.0","method":"exit"}`))

	var output bytes.Buffer
	srv := NewServer(&output)
	srv.DebounceWindow = 0
	require.NoError(t, srv.Serve(&input))
}
