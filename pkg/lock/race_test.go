package lock

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

func TestAcquireWithTimeout_ConcurrentContention(t *testing.T) {
	defer goleak.VerifyNone(t)

	lockPath := filepath.Join(t.TempDir(), "contended.lock")
	const workers = 6
	var active atomic.Int32
	var maxOverlap atomic.Int32
	var acquired atomic.Int32
	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := AcquireWithTimeout(lockPath, 3*time.Second)
			if err != nil {
				return
			}
			cur := active.Add(1)
			for {
				prev := maxOverlap.Load()
				if cur <= prev || maxOverlap.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			active.Add(-1)
			acquired.Add(1)
			require.NoError(t, l.Release())
		}()
	}
	wg.Wait()
	assert.Equal(t, int32(workers), acquired.Load())
	assert.Equal(t, int32(1), maxOverlap.Load(), "mutual exclusion must prevent overlapping holders")
}
