package visualize

import (
	"encoding/xml"
	"strings"
	"testing"

	"github.com/23skdu/terraform_ast/pkg/ast"
)

func FuzzRenderTransition(f *testing.F) {
	f.Add("Transition <A & B>", "dark", 1200, 800, "aws_vpc", "main", "aws_vpc", "primary")
	f.Add("", "light", 0, -10, "google_container_cluster", `gke["prod"]`, "google_container_cluster", `gke["main"]`)
	f.Add(`"quoted"`, "unknown", 400, 200, "r1", "a", "r2", "b")

	f.Fuzz(func(t *testing.T, title, theme string, width, height int, oldType, oldName, newType, newName string) {
		oldMod := &ast.ModuleInfo{
			ManagedResources: map[string]ast.ResourceDef{
				oldType + "." + oldName: {Type: oldType, Name: oldName},
			},
		}
		newMod := &ast.ModuleInfo{
			ManagedResources: map[string]ast.ResourceDef{
				newType + "." + newName: {Type: newType, Name: newName},
			},
		}
		shifts := ast.DetectAddressShifts(oldMod, newMod)
		svg, err := RenderTransition(oldMod, newMod, shifts, Options{
			Title:  title,
			Theme:  theme,
			Width:  width,
			Height: height,
		})
		if err != nil {
			t.Fatalf("RenderTransition returned unexpected error: %v", err)
		}
		if !strings.HasPrefix(string(svg), "<svg") {
			t.Fatalf("expected SVG prefix, got: %.40q", string(svg))
		}
		var doc any
		if err := xml.Unmarshal(svg, &doc); err != nil {
			t.Fatalf("RenderTransition produced invalid XML: %v", err)
		}
	})
}
