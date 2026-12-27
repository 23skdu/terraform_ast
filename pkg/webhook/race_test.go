package webhook

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

func TestWebhook_ConcurrentTimeoutAndNotify(t *testing.T) {
	defer goleak.VerifyNone(t)
	defer SetDefaultTimeout(defaultTimeout)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers*4)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 4; j++ {
				if (id+j)%2 == 0 {
					SetDefaultTimeout(2 * time.Second)
				}
				if err := Notify(srv.URL, Payload{ModuleName: "m", TotalBreaking: 1, Summary: "s"}); err != nil {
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

	defaultClientMu.RLock()
	c := defaultClient
	defaultClientMu.RUnlock()
	if c != nil && c.HTTPClient != nil {
		c.HTTPClient.CloseIdleConnections()
	}
}
