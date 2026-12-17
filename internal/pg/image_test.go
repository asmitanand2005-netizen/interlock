package pg

import (
	"os"
	"regexp"
	"testing"
)

// TestImagePinnedTheSame checks that docker-compose.yml and CI pin the same
// PostgreSQL image by digest. If they drift apart, local and CI results could
// come from different builds.
func TestImagePinnedTheSame(t *testing.T) {
	re := regexp.MustCompile(`postgres:16@sha256:[0-9a-f]{64}`)
	var images []string
	for _, path := range []string{"../../docker-compose.yml", "../../.github/workflows/ci.yml"} {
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
	if images[0] != images[1] {
		t.Fatalf("compose pins %s but CI pins %s", images[0], images[1])
	}
}
