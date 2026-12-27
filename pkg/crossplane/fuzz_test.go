package crossplane

import (
	"os"
	"path/filepath"
	"testing"
)

func FuzzLoadComposition(f *testing.F) {
	f.Add([]byte("apiVersion: apiextensions.crossplane.io/v1\nkind: Composition\nspec:\n  compositeTypeRef:\n    apiVersion: example.org/v1\n    kind: XNet\n  resources:\n    - name: vpc\n      base:\n        apiVersion: ec2.aws.upbound.io/v1beta1\n        kind: VPC\n"))
	f.Add([]byte("kind: WrongKind\n"))
	f.Add([]byte(":::invalid yaml"))
	f.Add([]byte(""))

	f.Fuzz(func(t *testing.T, data []byte) {
		path := filepath.Join(t.TempDir(), "comp.yaml")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		comp, err := Load(path)
		if err != nil {
			return
		}
		if comp.Kind != "" && comp.Kind != "Composition" {
			t.Fatalf("accepted unexpected composition kind %q", comp.Kind)
		}
		if diff := Compare(comp, comp); diff.HasDrift {
			t.Fatalf("self-compare reported drift: %+v", diff)
		}
	})
}

func FuzzLoadClaim(f *testing.F) {
	f.Add([]byte("apiVersion: example.org/v1\nkind: Claim\nspec:\n  compositeTypeRef:\n    apiVersion: example.org/v1\n    kind: XNet\n  parameters:\n    size: small\n"))
	f.Add([]byte("kind: Composition\n"))
	f.Add([]byte(":::invalid yaml"))
	f.Add([]byte(""))

	f.Fuzz(func(t *testing.T, data []byte) {
		path := filepath.Join(t.TempDir(), "claim.yaml")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		claim, err := LoadClaim(path)
		if err != nil {
			return
		}
		if claim.Kind != "" && claim.Kind != "Claim" {
			t.Fatalf("accepted unexpected claim kind %q", claim.Kind)
		}
		if diff := CompareClaims(claim, claim); diff.HasDrift {
			t.Fatalf("self-compare claim reported drift: %+v", diff)
		}
	})
}
