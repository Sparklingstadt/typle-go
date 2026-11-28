package workspace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// tests/fixtures/demo-workspace.json is typle-r's demoWorkspace (src/server/demoWorkspace.ts) at a few times, written
// by typle-r's own TypeScript: the Go sample must be the same workspace.
func TestDemoWorkspaceMatchesTypleR(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "tests", "fixtures", "demo-workspace.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Now       string          `json:"now"`
		Workspace json.RawMessage `json:"workspace"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		now, err := time.Parse(time.RFC3339Nano, c.Now)
		if err != nil {
			t.Fatal(err)
		}
		change, err := DemoWorkspace(now, DemoFollowed)
		if err != nil {
			t.Fatal(err)
		}
		lists, err := Encode(change.Lists)
		if err != nil {
			t.Fatal(err)
		}
		packs, err := EncodePacks(change.Packs)
		if err != nil {
			t.Fatal(err)
		}
		devices, err := EncodeDevices(change.Devices)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]any{}
		for name, part := range map[string][]byte{"lists": lists, "packs": packs, "devices": devices} {
			var value any
			if err := json.Unmarshal(part, &value); err != nil {
				t.Fatal(err)
			}
			got[name] = value
		}
		got["interests"] = []any{change.Interests[0], change.Interests[1]}
		var want map[string]any
		json.Unmarshal(c.Workspace, &want)
		for _, part := range []string{"lists", "packs", "devices", "interests"} {
			if !reflect.DeepEqual(got[part], want[part]) {
				g, _ := json.MarshalIndent(got[part], "", " ")
				w, _ := json.MarshalIndent(want[part], "", " ")
				os.WriteFile(filepath.Join(t.TempDir(), "got.json"), g, 0o644)
				t.Fatalf("%s at %s differs from typle-r's:\ngot  %.1500s\nwant %.1500s", part, c.Now, g, w)
			}
		}
		// The saved workspace reads back as a valid one.
		if _, err := Decode(lists, devices, packs); err != nil {
			t.Fatalf("demo workspace at %s does not decode: %v", c.Now, err)
		}
	}
}
