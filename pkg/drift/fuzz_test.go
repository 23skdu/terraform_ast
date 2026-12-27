package drift

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func FuzzLoadSnapshot(f *testing.F) {
	f.Add([]byte(`{"resources":[{"address":"aws_vpc.main","attributes":{"cidr":"10.0.0.0/16"}}]}`))
	f.Add([]byte(`{"resources":[]}`))
	f.Add([]byte(`{"resources":null}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"resources":[{"address":""}]}`))
	f.Add([]byte(`{"resources":[{"address":"a"},{"address":"a"}]}`))
	f.Add([]byte(`not json`))

	f.Fuzz(func(t *testing.T, data []byte) {
		path := filepath.Join(t.TempDir(), "snap.json")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		snap, err := LoadSnapshot(path)
		if err != nil {
			return
		}
		seen := make(map[string]struct{}, len(snap.Resources))
		for _, r := range snap.Resources {
			addr := strings.TrimSpace(r.Address)
			if addr == "" {
				t.Fatalf("accepted snapshot with empty resource address")
			}
			if _, dup := seen[addr]; dup {
				t.Fatalf("accepted snapshot with duplicate address %q", addr)
			}
			seen[addr] = struct{}{}
		}
	})
}

func FuzzCompareSnapshots(f *testing.F) {
	f.Add("aws_vpc.a", "cidr", "10.0.0.0/16", "aws_vpc.a", "cidr", "10.1.0.0/16")
	f.Add("aws_vpc.a", "k", "v", "aws_vpc.b", "k", "v")
	f.Add("", "", "", "", "", "")

	f.Fuzz(func(t *testing.T, aAddr, aKey, aVal, bAddr, bKey, bVal string) {
		base := Snapshot{Resources: []Resource{{Address: aAddr, Attributes: map[string]any{aKey: aVal}}}}
		live := Snapshot{Resources: []Resource{{Address: bAddr, Attributes: map[string]any{bKey: bVal}}}}

		r1 := CompareSnapshots(base, live)
		r2 := CompareSnapshots(base, live)
		if !reflect.DeepEqual(r1, r2) {
			t.Fatalf("CompareSnapshots not deterministic: %+v vs %+v", r1, r2)
		}
		expectedDrift := len(r1.Added) > 0 || len(r1.Removed) > 0 || len(r1.Changed) > 0
		if r1.HasDrift != expectedDrift {
			t.Fatalf("HasDrift=%v disagrees with diff counts", r1.HasDrift)
		}
		id := CompareSnapshots(base, base)
		if id.HasDrift {
			t.Fatalf("identity comparison reported drift: %+v", id)
		}
	})
}
