package cubrid

import (
	"os/exec"
	"regexp"
	"testing"
)

// The result line of a top-level test. Results of subtests are indented.
var dialectorResult = regexp.MustCompile(`(?m)^--- (PASS|SKIP|FAIL): \S+`)

// TestDialectorIntegration runs the live tests of the GORM dialector on the same
// server. The dialector is a separate module, so that the driver needs no GORM,
// and ./... does not reach it from here. Without this test no job would run
// them, because the live jobs only test ./... of this module.
func TestDialectorIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	cmd := exec.Command("go", "test", "-tags=integration", "-run=Integration", "-count=1", "-timeout=5m", "-v", "./...")
	cmd.Dir = "dialector"
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatalf("live tests of the dialector: %v", err)
	}
	results := dialectorResult.FindAllStringSubmatch(string(out), -1)
	if len(results) == 0 {
		t.Fatal("no live test of the dialector ran")
	}
	for _, result := range results {
		if result[1] != "PASS" {
			t.Errorf("%s: a live test must not be skipped", result[0])
		}
	}
}
