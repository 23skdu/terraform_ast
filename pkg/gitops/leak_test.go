package gitops

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

func TestRepositoryCache_ConcurrentNoLeak(t *testing.T) {
	defer goleak.VerifyNone(t)

	repoDir, _ := createTestRepoWithTags(t)
	cache := NewRepositoryCache()
	defer cache.Clear()

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dir, err := cache.GetOrExtract(repoDir, "v1.0.0", func() (string, error) {
				return os.MkdirTemp("", "goleak_gitops_*")
			})
			if err != nil {
				errs <- err
				return
			}
			if _, statErr := os.Stat(filepath.Join(dir, "README.md")); statErr != nil {
				errs <- statErr
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
}
