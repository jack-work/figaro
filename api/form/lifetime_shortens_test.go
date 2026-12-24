package form

import (
	"encoding/json"
	"os"
	"testing"
)

// The daemon's tool-lifetime rule and succeed's up-front check both call
// LifetimeShortens; these rows are that rule.
func TestLifetimeShortensRows(t *testing.T) {
	raw, err := os.ReadFile("testdata/lifetime_shortens.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Name     string `json:"name"`
		Old      string `json:"old"`
		Next     string `json:"next"`
		Shortens bool   `json:"shortens"`
		Err      bool   `json:"err"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			got, err := LifetimeShortens(row.Old, row.Next)
			if got != row.Shortens || (err != nil) != row.Err {
				t.Fatalf("LifetimeShortens(%q, %q) = %v, %v; want %v, err %v", row.Old, row.Next, got, err, row.Shortens, row.Err)
			}
		})
	}
}
