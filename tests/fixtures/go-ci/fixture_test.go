package fixture

import "testing"

func TestGovernedEnvironment(t *testing.T) {
	if got := Environment(); got != "enabled" {
		t.Fatalf("go test did not receive governed environment: %q", got)
	}
}
