//go:build fixture_generated

package fixture

import "testing"

func TestGeneratedInput(t *testing.T) {
	if got := GeneratedID(); got != "00000000-0000-0000-0000-000000000000" {
		t.Fatal(got)
	}
}
