package pg

import (
	"os"
	"regexp"
	"testing"
)

// TestImagePinnedTheSame checks that docker-compose.yml and both CI
// workflows pin the same PostgreSQL image by digest. If they drift apart, local and CI results could
// come from different builds.
func TestImagePinnedTheSame(t *testing.T) {
	re := regexp.MustCompile(`postgres:16@sha256:[0-9a-f]{64}`)
	var images []string
	paths := []string{"../../docker-compose.yml", "../../.github/workflows/ci.yml", "../../.github/workflows/interlock-check.yml"}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		found := re.FindAllString(string(data), -1)
		if len(found) != 1 {
			t.Fatalf("%s: want exactly one pinned postgres:16@sha256 image, found %v", path, found)
		}
		images = append(images, found[0])
	}
	for i := 1; i < len(images); i++ {
		if images[i] != images[0] {
			t.Fatalf("%s pins %s but %s pins %s", paths[0], images[0], paths[i], images[i])
		}
	}
}
