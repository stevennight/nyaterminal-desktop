package version

import "testing"

func TestCompareSemVerPrecedence(t *testing.T) {
	ordered := []string{
		"1.0.0-alpha",
		"1.0.0-alpha.1",
		"1.0.0-alpha.beta",
		"1.0.0-beta",
		"1.0.0-beta.2",
		"1.0.0-beta.11",
		"1.0.0-rc.1",
		"1.0.0",
		"1.0.24-beta.2",
		"1.0.24-beta.10",
		"1.0.24",
		"1.1.0-alpha.1",
		"1.1.0",
	}
	for i := 0; i < len(ordered); i++ {
		if got := Compare(ordered[i], ordered[i]); got != 0 {
			t.Fatalf("Compare(%q, %q) = %d, want 0", ordered[i], ordered[i], got)
		}
		for j := i + 1; j < len(ordered); j++ {
			if got := Compare(ordered[i], ordered[j]); got != -1 {
				t.Fatalf("Compare(%q, %q) = %d, want -1", ordered[i], ordered[j], got)
			}
			if got := Compare(ordered[j], ordered[i]); got != 1 {
				t.Fatalf("Compare(%q, %q) = %d, want 1", ordered[j], ordered[i], got)
			}
		}
	}
}

func TestCompareHandlesPrefixesAndBuildMetadata(t *testing.T) {
	equalPairs := [][2]string{
		{"v1.0.24", "1.0.24"},
		{"desktop-v1.0.24-beta.2", "1.0.24-beta.2"},
		{"1.0.24+build.1", "1.0.24+build.2"},
		{"v1.0.24-beta.1+abc", "1.0.24-beta.1+xyz"},
	}
	for _, pair := range equalPairs {
		if got := Compare(pair[0], pair[1]); got != 0 {
			t.Fatalf("Compare(%q, %q) = %d, want 0", pair[0], pair[1], got)
		}
	}
	if got := Compare("1.0.0-1", "1.0.0-alpha"); got != -1 {
		t.Fatalf("numeric prerelease should precede alphanumeric, got %d", got)
	}
}
