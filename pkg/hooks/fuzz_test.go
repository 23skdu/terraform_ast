package hooks

import (
	"bytes"
	"strings"
	"testing"
)

func FuzzRunPhase(f *testing.F) {
	f.Add("pre-analysis", "pre-analysis", "hook-1", "")
	f.Add("", "pre-analysis", "hook-2", "   ")
	f.Add("post-analysis", "pre-analysis", "hook-3", "")
	f.Add("custom", "custom", "hook-4", "\t")

	f.Fuzz(func(t *testing.T, hookPhase, targetPhase, name, wsCmd string) {
		// Constrain to empty/whitespace commands so fuzzing never executes arbitrary binaries.
		cmd := ""
		if strings.TrimSpace(wsCmd) == "" {
			cmd = wsCmd
		}
		var out, errBuf bytes.Buffer
		h := Hook{Name: name, Command: cmd, Phase: hookPhase}
		err := RunPhase([]Hook{h}, targetPhase, &out, &errBuf)

		effectivePhase := hookPhase
		if effectivePhase == "" {
			effectivePhase = "pre-analysis"
		}
		if effectivePhase == targetPhase {
			if err == nil {
				t.Fatalf("expected empty command hook in matching phase %q to fail", targetPhase)
			}
		} else if err != nil {
			t.Fatalf("non-matching phase (%q vs %q) should not fail, got: %v", effectivePhase, targetPhase, err)
		}
	})
}
