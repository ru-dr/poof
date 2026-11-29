// Package modes holds the answer modes and the auto router, built from the config (poof.yaml). the browser only
// ever sends a mode id; search settings, budgets and model chains live in the config.
package modes

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"poof/internal/config"
	"poof/internal/llm"
)

type Mode struct {
	ID            string
	Description   string
	Search        bool           // run a searxng search
	SearchIf      *regexp.Regexp // when set, search only if the question matches (otherwise answer from the model)
	Read          bool           // fetch the url in the question instead of searching
	Categories    string         // searxng categories
	TimeRange     string         // searxng time_range
	AlsoSearch    []string       // more queries run alongside and merged in (set per question, not configured)
	OpenTop       bool           // read into the best hit like a pasted link (set per question: "read the github user x")
	QuerySuffix   string         // appended to the search query
	WideTimeRange string         // also run a general web search limited to this range, and merge it in
	Fresh         bool           // newest first, one story per site, stale ones dropped
	Undated       bool           // ignore page dates
	Pages         int            // pages to read
	PageChars     int            // text kept per page
	MaxTokens     int
	Weight        int    // rate-limit cost
	Status        string // first status line the user sees
	Style         string // answer style, goes into the system prompt
	Chain         []string
	CiteChain     []string // used instead of Chain when the prompt has sources; leads with a model that cites well
	Auto          bool     // the router may pick it; false = only when chosen
	AlwaysWeb     bool     // a "no web" decision never switches search off
	OfflineMode   string   // mode used when the web is switched off ("" = this mode without search)
	Unsure        bool     // picked by the word rules: a cheap model check decides on the web
	base          bool     // as configured (not an online or offline copy)
}

// DiagramRules keep generated mermaid valid and readable in poof's renderer. every mode follows them when asked to draw.
const DiagramRules = "use flowchart TD or LR, sequenceDiagram, or mindmap; at most 12 nodes; in flowcharts write nodes as A[\"short label\"] " +
	"with plain words inside the quotes; in sequence diagrams write participant names as single plain words without quotes; " +
	"no styling, classDef or click lines"

type rule struct {
	match string         // built-in matcher: url, tech, long
	re    *regexp.Regexp // or a pattern
	mode  string
	firm  bool
}

// the active configuration. Configure replaces it at startup; init loads the built-in default so tests and
// tools work without a config file.
var (
	all         map[string]*Mode
	Order       []string // mode ids in the order people see them
	rules       []rule
	kindMode    map[string]string
	kindMeans   map[string]string
	Kinds       []string // question kinds the classifier picks from
	defaultMode string
	aboutMode   string
	onlineMode  string
	RouterChain []string // answers the one-word "does this need the web?" check
	reAboutPoof *regexp.Regexp
	reGreeting  *regexp.Regexp
)

func init() {
	if err := Configure(config.Default()); err != nil {
		panic(err)
	}
}

// Configure builds the modes, chains and routing rules from c. the config is already checked (config.Parse),
// so errors here are only regexes.
func Configure(c config.Config) error {
	chain := func(name string) []string { return slices.Clone(c.Chains[name]) }
	am := map[string]*Mode{}
	var order []string
	for _, mc := range c.Modes {
		m := &Mode{ID: mc.ID, Description: mc.Description, Search: mc.Search, Read: mc.Read, Categories: mc.Categories,
			TimeRange: mc.TimeRange, QuerySuffix: mc.QuerySuffix, WideTimeRange: mc.WideTimeRange, Fresh: mc.Fresh,
			Undated: mc.Undated, Pages: mc.Pages, PageChars: mc.PageChars, MaxTokens: mc.MaxTokens, Weight: mc.Weight,
			Status: mc.Status, Style: strings.ReplaceAll(mc.Style, "{diagram_rules}", DiagramRules),
			Chain: chain(mc.Chain), Auto: mc.Auto == nil || *mc.Auto, AlwaysWeb: mc.AlwaysWeb,
			OfflineMode: mc.Offline, Unsure: mc.Unsure, base: true}
		if mc.CiteChain != "" {
			m.CiteChain = chain(mc.CiteChain)
		}
		if mc.SearchIf != "" {
			re, err := regexp.Compile(mc.SearchIf)
			if err != nil {
				return fmt.Errorf("modes.%s.search_if: %w", mc.ID, err)
			}
			m.SearchIf = re
		}
		am[m.ID] = m
		order = append(order, m.ID)
	}
	var rs []rule
	for i, rc := range c.Routing.Rules {
		r := rule{match: rc.Match, mode: rc.Mode, firm: rc.Firm}
		if rc.Pattern != "" {
			re, err := regexp.Compile(rc.Pattern)
			if err != nil {
				return fmt.Errorf("routing.rules[%d]: %w", i, err)
			}
			r.re = re
		}
		rs = append(rs, r)
	}
	km, means := map[string]string{}, map[string]string{}
	var kinds []string
	for _, k := range c.Routing.Kinds {
		kinds = append(kinds, k.Kind)
		means[k.Kind] = k.Means
		if k.Mode != "" {
			km[k.Kind] = k.Mode
		}
	}
	about, greet, err := siteRegexps(c.Site.Name)
	if err != nil {
		return err
	}
	all, Order, rules, kindMode, kindMeans, Kinds = am, order, rs, km, means, kinds
	defaultMode, aboutMode, onlineMode = c.Routing.Default, c.Routing.About, c.Routing.Online
	RouterChain = chain(c.Routing.CheckChain)
	reAboutPoof, reGreeting = about, greet
	return nil
}

// KindsHelp describes each classifier kind in one line, for the classifier's instructions.
func KindsHelp() string {
	var b strings.Builder
	b.WriteString("What the user wants.")
	for _, k := range Kinds {
		if kindMeans[k] != "" {
			fmt.Fprintf(&b, " %s: %s.", k, kindMeans[k])
		}
	}
	return b.String()
}

// ChainFor picks the model chain for an answer with or without sources. prefer (the model that wrote the
// previous answer, for follow-ups) goes first when it is a model poof already uses somewhere, so a browser can
// keep a conversation on one model but can never name an arbitrary or costlier one.
func (m *Mode) ChainFor(hasSources bool, prefer string) []string {
	base := m.Chain
	if hasSources && len(m.CiteChain) > 0 {
		base = m.CiteChain
	}
	if prefer == "" || !Known(prefer) {
		return base
	}
	out := []string{prefer, llm.Tier} // its own tier, so the live sort can't move it
	for _, r := range base {
		if r != prefer {
			out = append(out, r)
		}
	}
	return out
}

// Known reports whether ref appears in any mode's chains.
func Known(ref string) bool {
	for _, m := range all {
		if ref != llm.Tier && (slices.Contains(m.Chain, ref) || slices.Contains(m.CiteChain, ref)) {
			return true
		}
	}
	return false
}

// RouterPrompt asks for a single word so the check costs a few tokens.
const RouterPrompt = "Decide whether answering the user's message well needs a web search. Reply with exactly one word.\n" +
	"web: it needs current, local or specific facts that change or that you may not know: news, prices, scores, weather, " +
	"schedules, people, companies, products, places, laws, statistics, dates of recent events, or anything after your training.\n" +
	"none: general knowledge, definitions, explanations of how things work, history that does not change, advice, opinions, " +
	"writing, rewriting, translation, maths, code without a specific library or error, or small talk."

// Unsure reports whether the router fell back to a default, so a cheap model check can decide if the web is needed.
func Unsure(m *Mode, auto bool) bool { return auto && m.Unsure }

// ForKind returns the mode for a router kind.
func ForKind(kind string) (*Mode, bool) {
	m, ok := all[kindMode[kind]]
	return m, ok
}

// Firm reports whether the word rules are certain enough that the router is not asked:
// a question about the site or small talk, or any rule marked firm.
func Firm(q string) bool {
	if AboutPoof(q) {
		return true
	}
	s := strings.ToLower(q)
	for _, r := range rules {
		if r.firm && r.matches(q, s) {
			return true
		}
	}
	return false
}

func (r rule) matches(q, s string) bool {
	switch r.match {
	case "url":
		return URL.MatchString(q)
	case "current":
		return Current(q)
	case "long":
		return len(strings.Fields(s)) > 18
	}
	return r.re != nil && r.re.MatchString(s)
}

// NeedsWebAlways reports modes whose whole point is the web, so a "no web" decision never switches search off.
func (m *Mode) NeedsWebAlways() bool { return m.AlwaysWeb || m.Read }

// Base reports whether m is a mode as configured, not an online or offline copy of one.
func (m *Mode) Base() bool { return m.base }

// Online returns a copy of m that always searches. a mode with no search setup becomes routing.online.
func Online(m *Mode) *Mode {
	if !m.Search && !m.Read && m.Pages == 0 {
		if o, ok := all[onlineMode]; ok {
			return o
		}
	}
	c := *m
	c.Search, c.SearchIf, c.base = true, nil, false
	return &c
}

// Force applies a manual web choice ("on" or "off") to m, overriding both the mode and the router.
func Force(m *Mode, web string) *Mode {
	switch web {
	case "on":
		if m.Read {
			return m
		}
		return Online(m)
	case "off":
		if o, ok := all[m.OfflineMode]; ok {
			return o
		}
		c := Offline(m)
		c.Read = false
		return c
	}
	return m
}

// Offline returns a copy of m that answers from the model alone, keeping its style and budget.
func Offline(m *Mode) *Mode {
	c := *m
	c.Search, c.SearchIf, c.base = false, nil, false
	return &c
}

// OfflineFor is the mode for m when the router decides no web is needed: its offline mode, or m without search.
func OfflineFor(m *Mode) *Mode {
	if o, ok := all[m.OfflineMode]; ok {
		return o
	}
	return Offline(m)
}

// ReadMode is the first configured mode that reads a linked page.
func ReadMode() (*Mode, bool) {
	for _, id := range Order {
		if all[id].Read {
			return all[id], true
		}
	}
	return nil, false
}

// Get returns a mode by id.
func Get(id string) (*Mode, bool) { m, ok := all[id]; return m, ok }

// WantsSearch reports whether this question should hit the web in mode m.
func (m *Mode) WantsSearch(q string) bool {
	return m.Search && (m.SearchIf == nil || m.SearchIf.MatchString(q))
}

// questions about poof itself: answered from the built-in brief, never searched
// (a web search for "who are you" finds a song, and "what is poof" finds dictionary slang)
// questions about the site itself: answered from the built-in brief, never searched
// (a web search for "who are you" finds a song, and "what is poof" finds dictionary slang). {name} is the site name.
const aboutPattern = `(?i)^\s*(who|what)\s+(are|r)\s+(you|u)\b|^\s*who\s+(made|built|created|runs|owns|developed|programmed)\s+(you|u|this|{name})\b|\b(your|{name}'?s)\s+(creator|developer|maker|owner)\b|\b(what|who)(\s+is|'s)\s+{name}\b|\babout\s+{name}\b|\b(support|fund|donate|donating|sponsor|help|use|trust)\s+(to\s+)?{name}\b|\b{name}\b.*\b(work|free|fund|donat|support|sponsor|privacy|private|save|store|log|ads?|money|made|built|run|cost)|\bare\s+you\s+(an?\s+)?(ai|bot|human|chatgpt|gpt|llm)\b|^\s*(can|could|do|does|will)\s+(you|u|{name})\s+(read|see|open|use|search|browse|remember|understand|handle|process|accept|do|speak|translate|write|code|summari[sz]e)(\s+[^\s?]+){0,3}\s*\??\s*$|^\s*(hi|hey|hello|hiya|yo|sup|thanks|thank you|thx|ty|ok|okay|cool|nice|great|lol|bye|good (morning|afternoon|evening|night))\b[\w\s,!?.'’]{0,40}$|\bhow\s+(are|r)\s+(you|u)\b|\bwhat'?s\s+up\b|\bhow'?s\s+it\s+going\b`

const greetingPattern = `(?i)^\s*(hi+|hey+|hello+|hiya|heya|yo|sup|hola|namaste|howdy|good (morning|afternoon|evening))(\s+(there|{name}))?\s*[!.?]*\s*$`

func siteRegexps(name string) (about, greet *regexp.Regexp, err error) {
	n := regexp.QuoteMeta(strings.ToLower(strings.TrimSpace(name)))
	if n == "" {
		n = "poof"
	}
	if about, err = regexp.Compile(strings.ReplaceAll(aboutPattern, "{name}", n)); err != nil {
		return nil, nil, err
	}
	greet, err = regexp.Compile(strings.ReplaceAll(greetingPattern, "{name}", n))
	return about, greet, err
}

// Greeting reports whether q is only a hello, which poof answers instantly without a model.
func Greeting(q string) bool { return reGreeting.MatchString(q) }

// AboutPoof reports whether q asks about poof itself (or only greets it).
func AboutPoof(q string) bool { return !URL.MatchString(q) && reAboutPoof.MatchString(q) }

// Pick resolves what the browser asked for. unknown ids, including "auto", go through the router,
// so nobody can force a costly path by sending a made-up mode. questions about the site use routing.about.
func Pick(requested, q string) (m *Mode, auto bool) {
	if a, ok := all[aboutMode]; ok && AboutPoof(q) {
		return a, requested != aboutMode
	}
	if m, ok := all[requested]; ok {
		return m, false
	}
	return all[Route(q)], true
}

// URL finds the first url in a question.
var URL = regexp.MustCompile(`https?://\S+`)

// questions whose answer changes with every release, for any product: the latest version, release notes, how to
// install or upgrade. models answer them from training data that is out of date ("learn" once taught go 1.21 when
// 1.27 was out), and search engines rank old release pages first, so they always search, newest pages first.
var (
	reRelease = regexp.MustCompile(`\b(latest|newest|current|recent|last|stable)\b[^?]{0,40}\b(versions?|releases?|builds?)\b|\b(versions?|releases?)\b[^?]{0,40}\b(latest|newest|current|now|today)\b|\b(changelog|release notes|what'?s new in)\b`)
	reInstall = regexp.MustCompile(`\b(how (do i|to|can i)|steps to|guide to)\b[^?]{0,15}\b(install|set ?up|upgrade|update|download)\b|^\s*(install(ing)?|set ?up|setting up|upgrad(e|ing)|download(ing)?)\b`)
	// the product is usually named right between "latest" and "version" ("the latest go version we have"), or after
	// "version of" ("current version of node.js"); otherwise whatever is left once the asking words are gone
	reReleaseBetween = regexp.MustCompile(`\b(?:latest|newest|current|recent|last|stable)\s+((?:[\w.+#-]+\s+){0,3}?[\w.+#-]+)\s+(?:stable\s+)?(?:versions?|releases?|builds?)\b`)
	reReleaseOf      = regexp.MustCompile(`\b(?:versions?|releases?|release notes|changelog)\s+(?:of|for)\s+(?:the\s+)?((?:[\w.+#-]+\s*){1,4})`)
	reReleaseWords   = regexp.MustCompile(`\b(what|whats|what's|which|is|are|was|were|the|a|an|of|for|in|on|to|me|us|we|i|you|tell|say|know|do|does|did|have|has|got|okay|ok|so|hey|hi|please|pls|can|could|would|there|available|out|now|right|today|currently|latest|newest|current|recent|last|new|stable|release notes|changelog|versions?|releases?|updates?|builds?)\b`)
)

// Current reports whether q asks for something that changes with every release (see reRelease).
func Current(q string) bool {
	s := strings.ToLower(q)
	return reRelease.MatchString(s) || reInstall.MatchString(s)
}

// CurrentQueries are the web searches for a Current question. a release question becomes "<product> latest version"
// and "<product> release notes": together they find the project's own download and release-history pages, where
// "latest go release" as typed finds news sites and pokemon go. an install question keeps its words and gets the year.
func CurrentQueries(q string, now time.Time) []string {
	s := strings.ToLower(q)
	if reRelease.MatchString(s) {
		clean := func(t string) string {
			return strings.Join(strings.Fields(strings.Trim(reReleaseWords.ReplaceAllString(t, " "), " ?!.,")), " ")
		}
		subject := ""
		for _, re := range []*regexp.Regexp{reReleaseBetween, reReleaseOf} {
			if m := re.FindStringSubmatch(s); m != nil && clean(m[1]) != "" {
				subject = clean(m[1])
				break
			}
		}
		if subject == "" {
			subject = clean(s)
		}
		if subject != "" {
			return []string{subject + " latest version", subject + " release notes"}
		}
	}
	return []string{strings.TrimRight(strings.TrimSpace(q), "?!. ") + " " + strconv.Itoa(now.Year())}
}

// asks to see pictures: "with images", "show me photos of", "pictures of a husky", "i need with image"
var reImages = regexp.MustCompile(`(?i)\b(with|show|give|find|see|send|get|need|want|any|some|add|include)\b[^?]{0,30}\b(images?|pictures?|pics|photos?|photographs?|illustrations?)\b|\b(images?|pictures?|pics|photos?)\s+(of|for|showing)\b`)

var reImageWords = regexp.MustCompile(`(?i)\b(search( the)? web( for)?|on the web|show( me)?|give( me)?|find( me)?|send( me)?|get( me)?|i need|i want|with|and|some|any|add|include|it|images?|pictures?|pics|photos?|photographs?|illustrations?|please|for)\b`)

// a short search ending in a picture word: "eiffel tower pictures", "aurora photos". not "how to resize images".
var reImagesTail = regexp.MustCompile(`(?i)^\s*(\S+\s+){1,4}(images|pictures|pics|photos|wallpapers)\s*$`)
var reImagesTask = regexp.MustCompile(`(?i)^\s*(how|what|why|when|convert|compress|resize|crop|optimi[sz]e|upload|download|delete|edit|best)\b`)

// WantsImages reports whether q asks to see pictures.
func WantsImages(q string) bool {
	return reImages.MatchString(q) || (reImagesTail.MatchString(q) && !reImagesTask.MatchString(q))
}

// ImageQuery strips the "show me images of" words, leaving the topic to search images for.
func ImageQuery(q string) string {
	return strings.Join(strings.Fields(reImageWords.ReplaceAllString(q, " ")), " ")
}

// Route picks a mode for "auto" from the wording of the question: the first matching rule in routing.rules,
// skipping modes that are opt-in only. no model call, microseconds.
func Route(q string) string {
	s := strings.ToLower(q)
	for _, r := range rules {
		if m, ok := all[r.mode]; ok && m.Auto && r.matches(q, s) {
			return r.mode
		}
	}
	return defaultMode
}
