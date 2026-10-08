package cmd

import "testing"

func TestEmbeddedPagesNotEmpty(t *testing.T) {
	if len(homePage) == 0 || len(demoPage) == 0 {
		t.Fatal("embedded page is empty — is the //go:embed line missing?")
	}
}
