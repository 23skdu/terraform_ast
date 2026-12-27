package modulegraph

import "testing"

func FuzzTopologicalOrder(f *testing.F) {
	f.Add("a", "b", "c", "a", "b", "b", "c")
	f.Add("a", "b", "c", "a", "b", "b", "a") // cycle
	f.Add("x", "x", "y", "x", "missing", "y", "x")
	f.Add("", "", "", "", "", "", "")

	f.Fuzz(func(t *testing.T, n1, n2, n3, e1From, e1To, e2From, e2To string) {
		g := &Graph{
			Nodes: []Node{{ID: n1, Kind: "module"}, {ID: n2, Kind: "module"}, {ID: n3, Kind: "resource"}},
			Edges: []Edge{{From: e1From, To: e1To}, {From: e2From, To: e2To}},
		}
		order, err := TopologicalOrder(g)
		if err != nil {
			return
		}
		uniqueNodes := map[string]struct{}{n1: {}, n2: {}, n3: {}}
		if len(order) != len(uniqueNodes) {
			t.Fatalf("order length %d != unique nodes %d", len(order), len(uniqueNodes))
		}
		pos := make(map[string]int, len(order))
		for i, id := range order {
			if _, dup := pos[id]; dup {
				t.Fatalf("duplicate node %q in topological order", id)
			}
			pos[id] = i
		}
		for _, e := range g.Edges {
			fromPos, okFrom := pos[e.From]
			toPos, okTo := pos[e.To]
			if okFrom && okTo && toPos >= fromPos {
				t.Fatalf("dependency %q (pos %d) must precede dependent %q (pos %d)", e.To, toPos, e.From, fromPos)
			}
		}
	})
}
