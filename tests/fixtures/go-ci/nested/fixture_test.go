package nested

import "testing"

func TestGovernedEnvironment(t *testing.T) {
	if got := Environment(); got != "enabled" {
		t.Fatalf("nested module did not receive governed environment: %q", got)
	}
}
