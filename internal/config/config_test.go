package config

import (
	"strings"
	"testing"
	"time"

	"poof"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestDefaultParses(t *testing.T) {
	c := Default()
	if len(c.Modes) == 0 || c.Routing.Default != "quick" || c.Server.RatePerMin != 12 || time.Duration(c.Server.CacheTTL) != 10*time.Minute {
		t.Fatalf("defaults: %+v", c.Server)
	}
	if ok, why := c.Providers["groq"].Active("groq", c.Gateway); ok || why != "no api key" {
		t.Errorf("groq without a key: %v %q", ok, why)
	}
	if ok, _ := c.Providers["kilo"].Active("kilo", c.Gateway); !ok {
		t.Error("keyless kilo should be on by default")
	}
	if c.Gateway.On() || c.Routing.Classifier.On() {
		t.Error("gateway and classifier need their variables")
	}
}

func TestEnvFillsValues(t *testing.T) {
	c, err := Parse(poof.DefaultConfig, env(map[string]string{
		"GROQ_API_KEY": "k", "POOF_RATE_PER_MIN": "30", "POOF_TRUST_CF": "1", "POOF_KILO": "off",
		"CF_ACCOUNT_ID": "acc", "POOF_AI_GATEWAY": "gw", "POOF_AI_GATEWAY_TOKEN": "t", "POOF_GATEWAY_KEYS": "openrouter",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Server.RatePerMin != 30 || !c.Server.TrustCF.Or(false) || *c.Providers["groq"].APIKey != "k" {
		t.Errorf("env not applied: %+v", c.Server)
	}
	if ok, _ := c.Providers["kilo"].Active("kilo", c.Gateway); ok {
		t.Error("POOF_KILO=off should disable kilo")
	}
	if !c.Gateway.On() || c.Gateway.URL != "https://gateway.ai.cloudflare.com/v1/acc/gw" {
		t.Errorf("gateway %+v", c.Gateway)
	}
	if ok, _ := c.Providers["openrouter"].Active("openrouter", c.Gateway); !ok {
		t.Error("openrouter's key is stored in the gateway, so it needs none here")
	}
	if ok, _ := c.Providers["workersai"].Active("workersai", c.Gateway); ok {
		t.Error("workersai without CF_AI_TOKEN")
	}
}

func TestCheckCatchesMistakes(t *testing.T) {
	bad := strings.Replace(string(poof.DefaultConfig), "chain: small\n    offline: raw", "chain: nope\n    offline: raw", 1)
	if _, err := Parse([]byte(bad), env(nil)); err == nil || !strings.Contains(err.Error(), `no chain "nope"`) {
		t.Errorf("unknown chain: %v", err)
	}
	if _, err := Parse([]byte("modes: [{id: a, chain: c}]\nchains: {c: [x:y]}\nrouting: {default: a}\nbogus: 1\n"), env(nil)); err == nil {
		t.Error("unknown key accepted")
	}
	if _, err := Parse([]byte("modes: [{id: a, chain: c}]\nchains: {c: [x:y]}\nrouting: {default: a}\n"), env(nil)); err == nil ||
		!strings.Contains(err.Error(), `provider "x"`) {
		t.Errorf("undefined provider: %v", err)
	}
	min := "providers: {x: {base_url: http://h}}\nmodes: [{id: a, chain: c}]\nchains: {c: [x:y]}\nrouting: {default: a}\n"
	if _, err := Parse([]byte(min), env(nil)); err != nil {
		t.Errorf("minimal config: %v", err)
	}
}
