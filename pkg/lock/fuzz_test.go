package lock

import (
	"os"
	"path/filepath"
	"testing"
)

func FuzzReadInfo(f *testing.F) {
	f.Add([]byte(`{"pid":1234,"host":"ci-runner","acquired_at":"2026-01-01T00:00:00Z"}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`not-json`))
	f.Add([]byte(``))

	f.Fuzz(func(t *testing.T, data []byte) {
		path := filepath.Join(t.TempDir(), "run.lock")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		_, _ = ReadInfo(path)
	})
}
