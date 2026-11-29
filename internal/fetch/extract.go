package fetch

import (
	"io"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"poof/internal/text"
)

// never prose, always dropped
var hardSkip = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Svg: true, atom.Iframe: true,
	atom.Template: true, atom.Object: true, atom.Canvas: true, atom.Select: true, atom.Button: true,
}

// page chrome, dropped when possible. real pages leave these unclosed often, so text without them
// is only used when enough of it survives.
var softSkip = map[atom.Atom]bool{
	atom.Nav: true, atom.Footer: true, atom.Header: true, atom.Form: true, atom.Aside: true,
}

// tags that end a line of text
var blockTags = map[atom.Atom]bool{
	atom.P: true, atom.Div: true, atom.Br: true, atom.Li: true, atom.Tr: true, atom.H1: true, atom.H2: true,
	atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true, atom.Pre: true, atom.Blockquote: true,
	atom.Section: true, atom.Article: true, atom.Table: true, atom.Dd: true, atom.Dt: true, atom.Figcaption: true,
}

// date meta tags, most specific first
var dateMeta = []string{"article:published_time", "og:published_time", "datepublished", "parsely-pub-date",
	"sailthru.date", "pubdate", "publishdate", "date", "dc.date", "dc.date.issued", "article:modified_time"}

var reLDDate = regexp.MustCompile(`"datePublished"\s*:\s*"([^"]+)"`)

// ParseDate reads the date formats found in meta tags, json-ld and search results.
func ParseDate(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05Z0700", "2006-01-02T15:04:05", "2006-01-02T15:04",
		"2006-01-02 15:04:05", "2006-01-02", time.RFC1123, time.RFC1123Z, "January 2, 2006", "Jan 2, 2006", "20060102"} {
		if t, err := time.Parse(layout, s); err == nil && t.Year() > 1990 {
			return t
		}
	}
	return time.Time{}
}

// ExtractHTML returns the page title and its readable text.
func ExtractHTML(r io.Reader) (title, body string) {
	p := ExtractPage(r)
	return p.Title, p.Text
}

// ExtractPage returns title, readable text and publish date. text prefers, in order: <main>/<article> without
// chrome, the whole page without chrome, then the whole page with chrome, taking the first with enough text.
func ExtractPage(r io.Reader) Page {
	z := html.NewTokenizer(r)
	var title string
	metas := map[string]string{}
	var timeAttr, ldDate string
	inLD := false
	var clean, cleanMain, loose, looseMain strings.Builder
	hard, soft, inMain, inTitle := 0, 0, 0, false
	var links []Link
	var linkText strings.Builder
	inLink := false
	write := func(s string) {
		if hard > 0 {
			return
		}
		loose.WriteString(s)
		if inMain > 0 {
			looseMain.WriteString(s)
		}
		if soft == 0 {
			clean.WriteString(s)
			if inMain > 0 {
				cleanMain.WriteString(s)
			}
		}
	}
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			p := Page{Title: strings.Join(strings.Fields(title), " "), Text: text.Collapse(loose.String()), Links: links}
			for _, b := range []*strings.Builder{&cleanMain, &clean, &looseMain, &loose} {
				if t := text.Collapse(b.String()); len(t) >= 400 {
					p.Text = t
					break
				}
			}
			for _, k := range dateMeta {
				if p.Published = ParseDate(metas[k]); !p.Published.IsZero() {
					break
				}
			}
			if p.Published.IsZero() {
				p.Published = ParseDate(ldDate)
			}
			if p.Published.IsZero() {
				p.Published = ParseDate(timeAttr)
			}
			for _, k := range []string{"og:image:secure_url", "og:image", "og:image:url", "twitter:image", "twitter:image:src"} {
				if v := strings.TrimSpace(metas[k]); v != "" && !strings.HasPrefix(v, "data:") {
					p.Image = v
					break
				}
			}
			return p
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			a := atom.Lookup(name)
			if hasAttr && (a == atom.Meta || a == atom.Time || a == atom.Script || a == atom.A) {
				attrs := map[string]string{}
				for {
					k, v, more := z.TagAttr()
					attrs[strings.ToLower(string(k))] = string(v)
					if !more {
						break
					}
				}
				switch a {
				case atom.Meta:
					key := strings.ToLower(attrs["property"] + attrs["name"] + attrs["itemprop"])
					if _, seen := metas[key]; !seen && attrs["content"] != "" {
						metas[key] = attrs["content"]
					}
				case atom.Time:
					if timeAttr == "" {
						timeAttr = attrs["datetime"]
					}
				case atom.Script:
					inLD = strings.Contains(attrs["type"], "ld+json")
				case atom.A:
					if h := strings.TrimSpace(attrs["href"]); h != "" && len(links) < maxLinks && tt == html.StartTagToken {
						links = append(links, Link{URL: h, Text: strings.TrimSpace(attrs["title"] + " " + attrs["aria-label"])})
						inLink = true
						linkText.Reset()
					}
				}
			}
			if tt == html.StartTagToken {
				switch {
				case hardSkip[a]:
					hard++
				case softSkip[a]:
					soft++
				}
			}
			if a == atom.Main || a == atom.Article {
				inMain++
				soft = 0 // content landmark: any unclosed chrome before it is over
			}
			if a == atom.Title {
				inTitle = true
			}
			if blockTags[a] {
				write("\n")
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			a := atom.Lookup(name)
			switch {
			case hardSkip[a] && hard > 0:
				hard--
			case softSkip[a] && soft > 0:
				soft--
			}
			if (a == atom.Main || a == atom.Article) && inMain > 0 {
				inMain--
			}
			if a == atom.Title {
				inTitle = false
			}
			if a == atom.Script {
				inLD = false
			}
			if a == atom.A && inLink {
				inLink = false
				l := &links[len(links)-1]
				l.Text = strings.Join(strings.Fields(linkText.String()+" "+l.Text), " ")
			}
			if blockTags[a] {
				write("\n")
			}
		case html.TextToken:
			if inLD && ldDate == "" {
				if m := reLDDate.FindSubmatch(z.Text()); m != nil {
					ldDate = string(m[1])
				}
			}
			if inTitle {
				if title == "" {
					title = strings.TrimSpace(string(z.Text()))
				}
				continue
			}
			if inLink && linkText.Len() < 200 {
				linkText.Write(z.Text())
				linkText.WriteByte(' ')
			}
			write(string(z.Text()))
			write(" ")
		}
	}
}
