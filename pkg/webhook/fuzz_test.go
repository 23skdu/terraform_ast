package webhook

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func FuzzNotifyPayload(f *testing.F) {
	f.Add("vpc", 3, "3 breaking changes")
	f.Add("", 0, "")
	f.Add("module/with\"quotes\nnewline", -1, "summary\twith\x00bytes")

	var mu sync.Mutex
	var last Payload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var p Payload
		if err := json.Unmarshal(body, &p); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		last = p
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	f.Cleanup(srv.Close)

	client := &Client{HTTPClient: srv.Client(), Timeout: 2 * time.Second}

	f.Fuzz(func(t *testing.T, modName string, totalBreaking int, summary string) {
		in := Payload{
			ModuleName:    modName,
			TotalBreaking: totalBreaking,
			Summary:       summary,
		}
		if err := client.Notify(srv.URL, in); err != nil {
			t.Fatalf("Notify failed: %v", err)
		}
		mu.Lock()
		got := last
		mu.Unlock()
		if got.TotalBreaking != in.TotalBreaking {
			t.Fatalf("TotalBreaking mismatch: got %d, want %d", got.TotalBreaking, in.TotalBreaking)
		}
	})
}
