package fetch

import (
	"strings"
	"testing"
)

func TestExtractPreviewImage(t *testing.T) {
	p := ExtractPage(strings.NewReader(`<html><head><meta property="og:image" content="/img/cover.jpg"><title>t</title></head><body><p>hi</p></body></html>`))
	if p.Image != "/img/cover.jpg" {
		t.Fatalf("image %q", p.Image)
	}
}
