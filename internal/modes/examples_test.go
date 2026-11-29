package modes

import "testing"

// the example questions on poof's first screen (web/assets/app.js EXAMPLES) must land in the mode they show off
func TestExampleQuestionsRoute(t *testing.T) {
	if !WantsImages("eiffel tower pictures") {
		t.Error("eiffel tower pictures: no image search")
	}
	if m := Route("space news today"); m != "news" {
		t.Errorf("space news today → %s", m)
	}
	if m := Route("latest go release"); m != "quick" || !Firm("latest go release") {
		t.Errorf("latest go release → %s", m)
	}
	for _, q := range []string{"how to resize images", "compress photos", "best cameras for photos"} {
		if WantsImages(q) {
			t.Errorf("%q is a task about pictures, not a request to see them", q)
		}
	}
}
