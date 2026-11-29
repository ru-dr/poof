// Package fetch downloads web pages for answers. it only ever connects to public addresses on ports 80 and 443,
// checked after dns resolution, so a search result or a pasted url cannot reach searxng, the vps or a private network.
package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"

	"poof/internal/text"
)

var ErrBlocked = errors.New("blocked address")

var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade nat
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), // nat64 can map onto private v4
	netip.MustParsePrefix("2001:db8::/32"),
}

// Public reports whether a is a routable internet address.
func Public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() || a.IsPrivate() || a.IsUnspecified() || a.IsLinkLocalUnicast() ||
		a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast() || a.IsMulticast() {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

type Fetcher struct {
	c  *http.Client
	ua string
}

// New returns a fetcher. site is the public url named in the user agent, so site owners can see who reads them.
func New(site string) *Fetcher {
	dialer := &net.Dialer{
		Timeout: 3 * time.Second,
		// runs for every connection, on the resolved address, so dns tricks and redirects are covered too
		Control: func(_, address string, _ syscall.RawConn) error {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if port != "80" && port != "443" {
				return ErrBlocked
			}
			a, err := netip.ParseAddr(host)
			if err != nil || !Public(a) {
				return ErrBlocked
			}
			return nil
		},
	}
	tr := &http.Transport{
		Proxy:                  nil,
		DialContext:            dialer.DialContext,
		TLSHandshakeTimeout:    3 * time.Second,
		ResponseHeaderTimeout:  4 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		MaxIdleConnsPerHost:    2,
		IdleConnTimeout:        30 * time.Second,
		ForceAttemptHTTP2:      true,
	}
	ua := "Mozilla/5.0 (compatible; poof/1.0)"
	if site != "" {
		ua = "Mozilla/5.0 (compatible; poof/1.0; +" + site + ")"
	}
	return &Fetcher{ua: ua, c: &http.Client{
		Transport: tr,
		Timeout:   6 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return ErrBlocked
			}
			return nil
		},
	}}
}

const maxPageBytes = 1_500_000

// Page is what poof keeps of a web page.
type Page struct {
	Title     string
	Text      string
	Published time.Time // zero when the page does not say
	Image     string    // the page's preview image (og:image), absolute, or ""
	Links     []Link    // links on the page, absolute after Page; for following a site's own deeper pages
}

// Link is one <a> on a page: where it goes and what it says.
type Link struct {
	URL  string
	Text string
}

const maxLinks = 600

// Page returns a page's title, readable text (cut to maxChars runes) and publish date.
func (f *Fetcher) Page(ctx context.Context, raw string, maxChars int) (Page, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Page{}, ErrBlocked
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Page{}, err
	}
	req.Header.Set("User-Agent", f.ua)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.9")
	req.Header.Set("Accept-Language", "en;q=0.9,*;q=0.5")
	res, err := f.c.Do(req)
	if err != nil {
		return Page{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return Page{}, fmt.Errorf("status %d", res.StatusCode)
	}
	ct, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	r := io.LimitReader(res.Body, maxPageBytes)
	var p Page
	switch ct {
	case "text/html", "application/xhtml+xml", "":
		p = ExtractPage(r)
	case "text/plain", "text/markdown":
		b, _ := io.ReadAll(r)
		p.Text = text.Collapse(string(b))
	default:
		return Page{}, fmt.Errorf("unsupported content type %q", ct)
	}
	p.Text = text.Clip(p.Text, maxChars)
	base := res.Request.URL // relative links resolve against the final (post-redirect) url
	links := p.Links[:0]
	for _, l := range p.Links {
		if lu, err := base.Parse(l.URL); err == nil && (lu.Scheme == "https" || lu.Scheme == "http") {
			lu.Fragment = ""
			l.URL = lu.String()
			links = append(links, l)
		}
	}
	p.Links = links
	if p.Image != "" { // relative og:image paths resolve against the final (post-redirect) url
		if iu, err := res.Request.URL.Parse(p.Image); err == nil && (iu.Scheme == "https" || iu.Scheme == "http") {
			p.Image = iu.String()
		} else {
			p.Image = ""
		}
	}
	return p, nil
}

const maxImageBytes = 2 << 20

// ImageTypes are the only image formats poof passes on. no svg: it can carry scripts.
var ImageTypes = map[string]bool{"image/jpeg": true, "image/png": true, "image/webp": true, "image/gif": true, "image/avif": true}

// Image downloads a preview image through the same public-addresses-only client, for the image proxy.
func (f *Fetcher) Image(ctx context.Context, raw string) (body []byte, contentType string, err error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, "", ErrBlocked
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", f.ua)
	req.Header.Set("Accept", "image/webp,image/avif,image/jpeg,image/png,image/gif;q=0.9")
	res, err := f.c.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("status %d", res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxImageBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(b) > maxImageBytes {
		return nil, "", errors.New("image too large")
	}
	ct := http.DetectContentType(b) // trust the bytes, not the header
	if !ImageTypes[ct] {
		if h, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type")); h == "image/avif" && ct == "application/octet-stream" {
			ct = h // DetectContentType does not know avif
		} else {
			return nil, "", fmt.Errorf("not an image (%s)", ct)
		}
	}
	return b, ct, nil
}
