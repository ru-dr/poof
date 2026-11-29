// Package config reads poof's settings from a yaml file (poof.yaml, built in as the default), with ${ENV}
// references filled in from the environment. secrets stay in the environment; everything else is in the file.
package config

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"poof"
)

type Config struct {
	Site      Site                `yaml:"site"`
	Server    Server              `yaml:"server"`
	BotCheck  BotCheck            `yaml:"bot_check"`
	Providers map[string]Provider `yaml:"providers"`
	Gateway   Gateway             `yaml:"gateway"`
	Chains    map[string][]string `yaml:"chains"`
	Modes     []Mode              `yaml:"modes"`
	Routing   Routing             `yaml:"routing"`
	Search    Search              `yaml:"search"`
	Fund      Fund                `yaml:"fund"`

	SessionKey []byte `yaml:"-"` // derived from Server.SessionKey, or random
	Source     string `yaml:"-"` // where the config came from, for the startup log
}

type Site struct {
	Name     string `yaml:"name"`
	URL      string `yaml:"url"`
	Greeting string `yaml:"greeting"`
	About    string `yaml:"about"`
}

type Server struct {
	Addr          string   `yaml:"addr"`
	TrustCF       Flag     `yaml:"trust_cloudflare"` // read the client ip from CF-Connecting-IP
	RatePerMin    int      `yaml:"rate_per_min"`     // per-visitor budget, in mode weight units
	MaxConcurrent int      `yaml:"max_concurrent"`   // answers generated at once, across everyone
	DailyMax      int      `yaml:"daily_max"`        // answers the whole site generates per utc day; 0 = no cap
	CacheTTL      Duration `yaml:"cache_ttl"`
	CacheMax      int      `yaml:"cache_max"`
	ThinkLimit    Duration `yaml:"think_limit"` // a model thinking this long without answering gives way to the next
	StatsToken    string   `yaml:"stats_token"` // bearer token for GET /api/stats; empty hides the endpoint
	SessionKey    string   `yaml:"session_key"`
}

type BotCheck struct {
	Sitekey string `yaml:"sitekey"`
	Secret  string `yaml:"secret"`
}

// Provider is any openai-compatible chat completions api.
type Provider struct {
	Label       string                    `yaml:"label"` // shown to people; the name when empty
	BaseURL     string                    `yaml:"base_url"`
	APIKey      *string                   `yaml:"api_key"` // nil: keyless. set but empty: the provider is skipped
	Requires    []string                  `yaml:"requires"`
	Enabled     Flag                      `yaml:"enabled"`
	Usage       bool                      `yaml:"usage"`        // accepts stream_options.include_usage
	Headers     map[string]string         `yaml:"headers"`      // empty values are dropped
	GatewayPath string                    `yaml:"gateway_path"` // path under Gateway.URL; "" = never through the gateway
	Options     map[string]map[string]any `yaml:"options"`      // per "#option" request fields, replacing the defaults
	Missing     []string                  `yaml:"-"`            // required variables that are empty
}

// Gateway is an optional proxy in front of providers that set gateway_path.
type Gateway struct {
	URL              string            `yaml:"url"`
	Requires         []string          `yaml:"requires"`
	Headers          map[string]string `yaml:"headers"`
	StoredKeys       string            `yaml:"stored_keys"` // comma list of providers whose keys live in the gateway
	StoredKeyHeaders map[string]string `yaml:"stored_key_headers"`
	Missing          []string          `yaml:"-"` // required variables that are empty
}

// On reports whether the gateway is configured.
func (g Gateway) On() bool { return g.URL != "" && len(g.Missing) == 0 }

// Stored reports whether the gateway holds provider name's api key.
func (g Gateway) Stored(name string) bool {
	for n := range strings.SplitSeq(g.StoredKeys, ",") {
		if strings.TrimSpace(n) == name {
			return true
		}
	}
	return false
}

// Active reports whether a provider should be used, and why not.
func (p Provider) Active(name string, g Gateway) (bool, string) {
	switch {
	case !p.Enabled.Or(true):
		return false, "disabled"
	case p.BaseURL == "":
		return false, "no base_url"
	case len(p.Missing) > 0:
		return false, "missing " + strings.Join(p.Missing, ", ")
	case p.APIKey != nil && *p.APIKey == "" && !(g.On() && p.GatewayPath != "" && g.Stored(name)):
		return false, "no api key"
	}
	return true, ""
}

type Mode struct {
	ID            string `yaml:"id"`
	Description   string `yaml:"description"`
	Search        bool   `yaml:"search"`
	SearchIf      string `yaml:"search_if"`
	Read          bool   `yaml:"read"`
	Categories    string `yaml:"categories"`
	TimeRange     string `yaml:"time_range"`
	QuerySuffix   string `yaml:"query_suffix"`
	WideTimeRange string `yaml:"wide_time_range"`
	Fresh         bool   `yaml:"fresh"`
	Pages         int    `yaml:"pages"`
	PageChars     int    `yaml:"page_chars"`
	MaxTokens     int    `yaml:"max_tokens"`
	Weight        int    `yaml:"weight"`
	Status        string `yaml:"status"`
	Style         string `yaml:"style"`
	Chain         string `yaml:"chain"`
	CiteChain     string `yaml:"cite_chain"`
	Auto          *bool  `yaml:"auto"` // nil = true
	AlwaysWeb     bool   `yaml:"always_web"`
	Offline       string `yaml:"offline"`
	Unsure        bool   `yaml:"unsure"`
	Undated       bool   `yaml:"undated"`
}

type Routing struct {
	Default    string     `yaml:"default"`
	About      string     `yaml:"about"`
	Online     string     `yaml:"online"`
	Rules      []Rule     `yaml:"rules"`
	Kinds      []Kind     `yaml:"kinds"`
	Classifier Classifier `yaml:"classifier"`
	CheckChain string     `yaml:"check_chain"`
}

type Rule struct {
	Match   string `yaml:"match"` // built-in matcher: url, tech, long
	Pattern string `yaml:"pattern"`
	Mode    string `yaml:"mode"`
	Firm    bool   `yaml:"firm"`
}

type Kind struct {
	Kind  string `yaml:"kind"`
	Mode  string `yaml:"mode"`
	Means string `yaml:"means"`
}

type Classifier struct {
	DailyMax int               `yaml:"daily_max"` // calls per utc day; past it the word rules decide. 0 = no cap
	URL      string            `yaml:"url"`
	Token    string            `yaml:"token"`
	Requires []string          `yaml:"requires"`
	Headers  map[string]string `yaml:"headers"`
	Missing  []string          `yaml:"-"`
}

// On reports whether the classifier is configured.
func (c Classifier) On() bool { return c.URL != "" && len(c.Missing) == 0 }

type Search struct {
	SearxURL  string   `yaml:"searxng_url"`
	SkipSites []string `yaml:"skip_sites"`
	NotNews   []string `yaml:"not_news"`
	FreeHosts []string `yaml:"free_hosts"`
}

type Fund struct {
	Goal           float64 `yaml:"goal"`
	Raised         float64 `yaml:"raised"`
	OpenCollective string  `yaml:"open_collective"`
	DonateURL      string  `yaml:"donate_url"`
	SponsorURL     string  `yaml:"sponsor_url"`
	IssuesURL      string  `yaml:"issues_url"`
	Costs          []Cost  `yaml:"costs"`
}

type Cost struct {
	Item string `yaml:"item" json:"item"`
	What string `yaml:"what" json:"what"`
	Cost string `yaml:"cost" json:"cost"`
	By   string `yaml:"by" json:"by,omitempty"`
}

// Flag is a yes/no setting that also reads "1", "on", "yes" and their opposites.
type Flag string

// Or returns the flag's value, or def when it is unset.
func (f Flag) Or(def bool) bool {
	switch strings.ToLower(strings.TrimSpace(string(f))) {
	case "1", "on", "yes", "true":
		return true
	case "0", "off", "no", "false":
		return false
	}
	return def
}

func (f *Flag) UnmarshalYAML(n *yaml.Node) error { *f = Flag(n.Value); return nil }

// Duration reads "10m", "90s" or 0.
type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if n.Value == "" || n.Value == "0" {
		*d = 0
		return nil
	}
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	*d = Duration(v)
	return nil
}

// Load reads the config named by POOF_CONFIG, else ./poof.yaml when there is one, else the built-in default.
func Load() (Config, error) {
	path := os.Getenv("POOF_CONFIG")
	if path == "" {
		if _, err := os.Stat("poof.yaml"); err == nil {
			path = "poof.yaml"
		}
	}
	raw, src := poof.DefaultConfig, "built-in poof.yaml"
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("config: %w", err)
		}
		raw, src = b, path
	}
	c, err := Parse(raw, os.LookupEnv)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", src, err)
	}
	c.Source = src
	return c, nil
}

// Default parses the built-in config with an empty environment. tests and packages that need a mode set use it.
func Default() Config {
	c, err := Parse(poof.DefaultConfig, func(string) (string, bool) { return "", false })
	if err != nil {
		panic("built-in poof.yaml: " + err.Error())
	}
	return c
}

// Parse reads a yaml config, filling ${NAME} and ${NAME:-fallback} from lookup.
func Parse(raw []byte, lookup func(string) (string, bool)) (Config, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return Config{}, err
	}
	expandNode(&doc, lookup)
	var c Config
	dec := doc
	if err := decodeStrict(&dec, &c); err != nil {
		return Config{}, err
	}
	c.defaults()
	missing := func(vars []string) []string {
		var out []string
		for _, v := range vars {
			if x, ok := lookup(v); !ok || x == "" {
				out = append(out, v)
			}
		}
		return out
	}
	for name, p := range c.Providers {
		p.Missing = missing(p.Requires)
		c.Providers[name] = p
	}
	c.Gateway.Missing = missing(c.Gateway.Requires)
	c.Routing.Classifier.Missing = missing(c.Routing.Classifier.Requires)
	if err := c.check(); err != nil {
		return Config{}, err
	}
	if c.Server.SessionKey != "" {
		sum := sha256.Sum256([]byte(c.Server.SessionKey))
		c.SessionKey = sum[:]
	} else {
		c.SessionKey = make([]byte, 32)
		_, _ = rand.Read(c.SessionKey)
		if c.BotCheck.Secret != "" {
			log.Print("server.session_key not set: bot-check sessions reset on every restart")
		}
	}
	if c.BotCheck.Secret != "" && c.BotCheck.Sitekey == "" {
		log.Print("bot_check.secret is set but bot_check.sitekey is empty: the page cannot pass the bot check")
	}
	return c, nil
}

// decodeStrict rejects unknown keys, so a typo in the file is an error instead of a silently ignored setting.
func decodeStrict(n *yaml.Node, v any) error {
	b, err := yaml.Marshal(n)
	if err != nil {
		return err
	}
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	return d.Decode(v)
}

var reVar = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:-([^}]*))?\}`)

// expandNode fills ${...} in every scalar. a scalar that changed is re-typed from its new text, so
// `rate_per_min: ${POOF_RATE_PER_MIN:-12}` is a number, unless it was quoted.
func expandNode(n *yaml.Node, lookup func(string) (string, bool)) {
	if n.Kind == yaml.ScalarNode && strings.Contains(n.Value, "${") {
		n.Value = reVar.ReplaceAllStringFunc(n.Value, func(m string) string {
			sm := reVar.FindStringSubmatch(m)
			if v, ok := lookup(sm[1]); ok && v != "" {
				return v
			}
			return sm[3]
		})
		if n.Style == 0 || n.Style == yaml.TaggedStyle {
			n.Tag = ""
			if n.Value == "" {
				n.Tag, n.Style = "!!str", yaml.DoubleQuotedStyle
			}
		}
	}
	for _, c := range n.Content {
		expandNode(c, lookup)
	}
}

func (c *Config) defaults() {
	if c.Site.Name == "" {
		c.Site.Name = "poof"
	}
	if c.Server.Addr == "" {
		c.Server.Addr = ":8080"
	}
	if c.Server.RatePerMin == 0 {
		c.Server.RatePerMin = 12
	}
	if c.Server.MaxConcurrent == 0 {
		c.Server.MaxConcurrent = 32
	}
	if c.Search.SearxURL == "" {
		c.Search.SearxURL = "http://localhost:8888"
	}
	if c.Fund.OpenCollective != "" { // the collective's own pages, unless set explicitly
		if c.Fund.DonateURL == "" {
			c.Fund.DonateURL = "https://opencollective.com/" + c.Fund.OpenCollective + "/donate"
		}
		if c.Fund.SponsorURL == "" {
			c.Fund.SponsorURL = "https://opencollective.com/" + c.Fund.OpenCollective + "/contact"
		}
	}
	for i := range c.Modes {
		m := &c.Modes[i]
		if m.Weight == 0 {
			m.Weight = 1
		}
		if m.MaxTokens == 0 {
			m.MaxTokens = 800
		}
	}
}

// check catches config mistakes at startup: unknown modes and chains, bad regexes, providers nobody defined.
func (c *Config) check() error {
	var errs []error
	ids := map[string]bool{}
	for _, m := range c.Modes {
		switch {
		case m.ID == "" || m.ID == "auto":
			errs = append(errs, fmt.Errorf("modes: a mode needs an id other than \"auto\""))
		case ids[m.ID]:
			errs = append(errs, fmt.Errorf("modes: %q is defined twice", m.ID))
		}
		ids[m.ID] = true
	}
	if len(c.Modes) == 0 {
		errs = append(errs, errors.New("modes: define at least one mode"))
	}
	mode := func(where, id string, optional bool) {
		if (id != "" || !optional) && !ids[id] {
			errs = append(errs, fmt.Errorf("%s: no mode %q", where, id))
		}
	}
	chain := func(where, name string, optional bool) {
		if name == "" && optional {
			return
		}
		if _, ok := c.Chains[name]; !ok {
			errs = append(errs, fmt.Errorf("%s: no chain %q", where, name))
		}
	}
	re := func(where, p string) {
		if _, err := regexp.Compile(p); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", where, err))
		}
	}
	for _, m := range c.Modes {
		chain("modes."+m.ID+".chain", m.Chain, false)
		chain("modes."+m.ID+".cite_chain", m.CiteChain, true)
		mode("modes."+m.ID+".offline", m.Offline, true)
		if m.SearchIf != "" {
			re("modes."+m.ID+".search_if", m.SearchIf)
		}
	}
	r := c.Routing
	mode("routing.default", r.Default, false)
	mode("routing.about", r.About, true)
	mode("routing.online", r.Online, true)
	chain("routing.check_chain", r.CheckChain, true)
	for i, rule := range r.Rules {
		where := fmt.Sprintf("routing.rules[%d]", i)
		mode(where, rule.Mode, false)
		switch {
		case rule.Match != "" && rule.Pattern != "":
			errs = append(errs, fmt.Errorf("%s: use match or pattern, not both", where))
		case rule.Match != "":
			if rule.Match != "url" && rule.Match != "current" && rule.Match != "long" {
				errs = append(errs, fmt.Errorf("%s: unknown matcher %q (url, current, long)", where, rule.Match))
			}
		case rule.Pattern != "":
			re(where, rule.Pattern)
		default:
			errs = append(errs, fmt.Errorf("%s: needs match or pattern", where))
		}
	}
	for _, k := range r.Kinds {
		mode("routing.kinds."+k.Kind, k.Mode, true)
	}
	for name, refs := range c.Chains {
		for _, ref := range refs {
			if ref == "|" {
				continue
			}
			p, _, ok := strings.Cut(ref, ":")
			if !ok {
				errs = append(errs, fmt.Errorf("chains.%s: %q is not provider:model", name, ref))
			} else if _, ok := c.Providers[p]; !ok {
				errs = append(errs, fmt.Errorf("chains.%s: %q uses provider %q, which is not under providers", name, ref, p))
			}
		}
	}
	return errors.Join(errs...)
}
