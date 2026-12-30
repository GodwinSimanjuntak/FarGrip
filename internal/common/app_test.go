package common

import (
	"path"
	"regexp"
	"strings"
	"testing"

	"fargrip/internal/testkit"
)

// The build scripts fill in the version and three other values by name. The linker says nothing about a name that does not exist, so a
// renamed variable would only show in the finished program.
func TestBuildVariables(t *testing.T) {
	files, err := testkit.GoFiles()
	if err != nil {
		t.Fatal(err)
	}
	for script, want := range map[string]int{"build.sh": 4, "build.ps1": 4, "Dockerfile": 1} {
		names := regexp.MustCompile(`-X fargrip/([a-z/]+)\.([A-Za-z0-9]+)=`).FindAllStringSubmatch(testkit.GoSource(t, script), -1)
		if len(names) != want {
			t.Errorf("%s fills in %d values, not %d", script, len(names), want)
		}
		for _, n := range names {
			found := 0
			for _, f := range files {
				if path.Dir(f) == n[1] && regexp.MustCompile(`(?m)^(var |\t)`+n[2]+`\s*(string\s*)?=`).MatchString(testkit.GoSource(t, f)) {
					found++
				}
			}
			if found != 1 {
				t.Errorf("%s: %s has %d variables called %s", script, n[1], found, n[2])
			}
		}
		if strings.Contains(testkit.GoSource(t, script), "-X main.") {
			t.Errorf("%s still fills in a variable of package main", script)
		}
	}
}
