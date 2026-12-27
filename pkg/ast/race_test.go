package ast

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

func TestModuleCacheAndInspect_ConcurrentStress(t *testing.T) {
	defer goleak.VerifyNone(t)

	root := t.TempDir()
	dirs := make([]string, 8)
	for i := range dirs {
		d := filepath.Join(root, fmt.Sprintf("mod-%d", i))
		require.NoError(t, os.MkdirAll(d, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(d, "main.tf"), []byte(fmt.Sprintf(`variable "v_%d" { type = string }`, i)), 0o600))
		dirs[i] = d
	}

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers*4)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			d := dirs[id%len(dirs)]
			for j := 0; j < 4; j++ {
				if _, err := Inspect(d); err != nil {
					errs <- err
				}
				if _, err := InspectSource(d, filepath.Join(d, "main.tf"), fmt.Sprintf(`variable "ov_%d_%d" { type = string }`, id, j)); err != nil {
					errs <- err
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
}
