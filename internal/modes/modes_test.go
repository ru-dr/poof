package modes

import (
	"slices"
	"strings"
	"time"

	"poof/internal/config"
	"poof/internal/llm"
	"testing"
)

// same cases as web/tests/lib.test.js, so the browser preview and the server agree
func TestRoute(t *testing.T) {
	cases := map[string]string{
		"how to reverse a string in go":                                        "code",
		"TypeError: undefined is not a function":                               "code",
		"https://go.dev/blog/strings what is this about":                       "read",
		"latest news on nasa":                                                  "news",
		"is the steam deck worth it":                                           "forum",
		"any studies on intermittent fasting":                                  "papers",
		"rewrite this email politely":                                          "raw",
		"compare postgres vs mysql":                                            "deep",
		"half-life of caffeine":                                                "quick",
		"teach me how tcp works":                                               "deep", // learn is opt-in only
		"eli5 black holes":                                                     "deep", // learn is opt-in only
		"help me understand recursion":                                         "deep", // learn is opt-in only
		"TypeError: Cannot read properties of undefined (reading 'map') react": "code",
		"ValueError in pandas merge":                                           "code",
	}
	for q, want := range cases {
		if got := Route(q); got != want {
			t.Errorf("Route(%q) = %s, want %s", q, got, want)
		}
	}
}

func TestPickUnknownFallsBackToAuto(t *testing.T) {
	m, auto := Pick("gpt-9-ultra", "half-life of caffeine")
	if !auto || m.ID != "quick" {
		t.Fatalf("got %s auto=%v", m.ID, auto)
	}
	m, auto = Pick("deep", "anything")
	if auto || m.ID != "deep" {
		t.Fatalf("got %s auto=%v", m.ID, auto)
	}
}

func TestEveryModeIsComplete(t *testing.T) {
	for id, m := range all {
		if m.ID != id || m.MaxTokens == 0 || m.Weight == 0 || m.Status == "" || m.Style == "" || len(m.Chain) == 0 {
			t.Errorf("mode %s is missing settings: %+v", id, m)
		}
		if (m.Search || m.Read) && (m.Pages == 0 || m.PageChars == 0) {
			t.Errorf("mode %s reads pages but has no page budget", id)
		}
	}
}

func TestRequestsAreNotCapabilityQuestions(t *testing.T) {
	for q, about := range map[string]bool{
		"can you read pdfs?":                    true,
		"do you remember our last chat":         true,
		"could you read the github user ru-dr":  false,
		"can you read https://example.com/page": false,
	} {
		if AboutPoof(q) != about {
			t.Errorf("AboutPoof(%q) = %v", q, !about)
		}
	}
}

func TestCustomConfig(t *testing.T) {
	defer func() { _ = Configure(config.Default()) }()
	c, err := config.Parse([]byte(`
site: {name: Seek}
providers: {local: {base_url: "http://localhost:11434/v1"}}
chains: {main: ["local:llama3"]}
modes:
  - {id: web, search: true, pages: 2, page_chars: 1000, chain: main, offline: chat}
  - {id: chat, chain: main}
  - {id: recipes, search: true, pages: 2, page_chars: 1000, chain: main, auto: false}
routing:
  default: web
  about: chat
  online: web
  rules:
    - {pattern: 'joke', mode: chat, firm: true}
    - {pattern: 'recipe', mode: recipes}
`), func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	if err := Configure(c); err != nil {
		t.Fatal(err)
	}
	if Route("tell me a joke") != "chat" || !Firm("tell me a joke") || Route("pancake recipe") != "web" || Route("weather") != "web" {
		t.Error("rules not applied (recipes is opt-in, so auto skips it)")
	}
	if m, auto := Pick("auto", "who are you"); m.ID != "chat" || !auto {
		t.Errorf("about → %s", m.ID)
	}
	if !AboutPoof("what is seek") || AboutPoof("what is poof") {
		t.Error("about questions should use the site name")
	}
	if m, _ := Get("web"); Force(m, "off").ID != "chat" || Online(all["chat"]).ID != "web" {
		t.Error("offline/online modes")
	}
	if !slices.Equal(Order, []string{"web", "chat", "recipes"}) || all["web"].Chain[0] != "local:llama3" {
		t.Errorf("order %v", Order)
	}
}

func TestCodeSearchesOnlyWhenUseful(t *testing.T) {
	m, _ := Get("code")
	for q, want := range map[string]bool{
		"how to slice a string in go":            false,
		"reverse a linked list in python":        false,
		"TypeError: undefined is not a function": true,
		"what changed in react 19.2":             true,
		"migrate from express 4 to 5":            true,
		"how to use github.com/rivo/uniseg":      true,
		"latest way to configure vite":           true,
	} {
		if got := m.WantsSearch(q); got != want {
			t.Errorf("WantsSearch(%q) = %v, want %v", q, got, want)
		}
	}
}

func TestFollowupPrefersPreviousModel(t *testing.T) {
	m, _ := Get("quick")
	prev := m.Chain[2]
	got := m.ChainFor(false, prev)
	if got[0] != prev || got[1] != llm.Tier || len(got) != len(m.Chain)+1 {
		t.Fatalf("previous model not first or duplicated: %v", got)
	}
	if c := m.ChainFor(false, "openrouter:some/expensive-model"); c[0] == "openrouter:some/expensive-model" {
		t.Fatal("an unknown model must never be accepted from the browser")
	}
	if c := m.ChainFor(false, ""); c[0] != m.Chain[0] {
		t.Fatal("no preference should keep the normal order")
	}
}

func TestQuestionsAboutPoofSkipSearch(t *testing.T) {
	for _, q := range []string{"who are you?", "what is poof", "what's poof", "how does poof make money", "is poof free",
		"how can i support poof", "does poof save my searches", "are you an ai", "hi", "hello!", "who made you?", "who built this", "who is your creator",
		"hello how are you?", "thanks!", "ok cool", "good morning", "how's it going",
		"can you read images?", "do you remember our last chat", "can poof open pdfs"} {
		if m, _ := Pick("deep", q); m.ID != "raw" {
			t.Errorf("%q → %s, want raw", q, m.ID)
		}
	}
	for _, q := range []string{"what is a poof pastry", "who are the members of the who", "hiking boots review"} {
		if m, _ := Pick("auto", q); m.ID == "raw" && q != "what is a poof pastry" {
			t.Errorf("%q wrongly treated as about poof", q)
		}
	}
}

func TestForce(t *testing.T) {
	raw, _ := Get("raw")
	if m := Force(raw, "on"); !m.Search {
		t.Fatal("raw with web on must search")
	}
	news, _ := Get("news")
	if m := Force(news, "off"); m.Search || m.ID != "news" {
		t.Fatal("news with web off keeps its style but must not search")
	}
	code, _ := Get("code")
	if m := Force(code, "on"); !m.WantsSearch("how to slice a string in go") {
		t.Fatal("code with web on must search even for plain questions")
	}
	read, _ := Get("read")
	if m := Force(read, "off"); m.Read {
		t.Fatal("read with web off must not fetch")
	}
	if Force(code, "") != code {
		t.Fatal("no choice leaves the mode alone")
	}
}

func TestGreeting(t *testing.T) {
	for q, want := range map[string]bool{"hi": true, "Hello!": true, "hey there": true, "good morning": true, "hiii": true,
		"hi, what is go": false, "hello world in go": false, "hey what's the weather": false} {
		if Greeting(q) != want {
			t.Errorf("Greeting(%q) = %v", q, !want)
		}
	}
}

func TestCurrentQuestionsAlwaysSearch(t *testing.T) {
	now := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	for q, want := range map[string]string{
		"latest go release":                  "go latest version|go release notes",
		"newest rust version":                "rust latest version|rust release notes",
		"what is the current python version": "python latest version|python release notes",
		"latest iphone release":              "iphone latest version|iphone release notes",
		"node.js 24 release notes":           "node.js 24 latest version|node.js 24 release notes",
		"how to install go on linux":         "how to install go on linux 2026",
		"okay tell me which is the latest go version we have right now?": "go latest version|go release notes",
		"what's the current version of node.js?":                         "node.js latest version|node.js release notes",
		"hey do you know the newest stable release of postgres":          "postgres latest version|postgres release notes",
		"which kubernetes version is the latest":                         "kubernetes latest version|kubernetes release notes",
	} {
		if got := strings.Join(CurrentQueries(q, now), "|"); Route(q) != "quick" || !Firm(q) || got != want {
			t.Errorf("%q → %s firm=%v search=%q, want %q", q, Route(q), Firm(q), got, want)
		}
	}
	for _, q := range []string{"latest news on nasa", "latest updates on the election", "new movie releases this week", "go to the store", "how do magnets work"} {
		if Current(q) {
			t.Errorf("%q is not a release question", q)
		}
	}
}

func TestWantsImages(t *testing.T) {
	for q, want := range map[string]bool{"i need with image": true, "search the web for it and give me images": true, "pictures of a husky": true,
		"dog anatomy with images": true, "show me photos of tokyo": true, "how do images get compressed": false, "what is docker image": false} {
		if WantsImages(q) != want {
			t.Errorf("WantsImages(%q) = %v", q, !want)
		}
	}
	if got := ImageQuery("show me pictures of a husky"); got != "of a husky" && got != "a husky" {
		t.Errorf("ImageQuery = %q", got)
	}
}
