package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"time"

	"poof/internal/answer"
	"poof/internal/search"
)

// preview images from news, blog and forum sources. the browser never loads them from the source site, which would
// show every reader's ip address to every outlet: poof fetches the image itself and passes it on. each link is signed
// with the server key, so /api/img only serves images poof itself picked and can't be used as an open proxy.

// imageModes show a row of source images above the answer
var imageModes = map[string]bool{"quick": true, "deep": true, "news": true, "forum": true, "read": true, "books": true}

func imagesFrom(d Deps) ImageFetcher {
	if d.Images != nil {
		return d.Images
	}
	if f, ok := d.Fetcher.(ImageFetcher); ok {
		return f
	}
	return nil
}

func (s *Server) proxyPath(u string) string {
	return "/api/img?u=" + url.QueryEscape(u) + "&s=" + s.imageSig(u)
}

func (s *Server) imageSig(u string) string {
	mac := hmac.New(sha256.New, s.cfg.SessionKey)
	mac.Write([]byte("img\x00" + u))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:18])
}

// addThumbs gives each source with a preview image a signed proxy path the page can load.
func (s *Server) addThumbs(mode string, src []answer.Source) {
	if s.images == nil || !imageModes[mode] {
		return
	}
	for i := range src {
		if u := src[i].Image; u != "" && len(u) < 2000 {
			src[i].Thumb = s.proxyPath(u)
		}
	}
}

// findImages runs a web image search for an image request and returns up to 8 pictures as signed proxy paths,
// each with the page it came from.
func (s *Server) findImages(ctx context.Context, q string) []map[string]string {
	if q == "" {
		return nil
	}
	ictx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	res, err := s.searcher.Search(ictx, search.Query{Q: q, Categories: "images"})
	if err != nil {
		return nil
	}
	var out []map[string]string
	seen := map[string]bool{}
	for _, r := range res {
		img := r.ThumbSrc
		if !strings.HasPrefix(img, "https://") {
			img = r.ImgSrc
		}
		if !strings.HasPrefix(img, "https://") || len(img) > 2000 || seen[img] || !strings.HasPrefix(r.URL, "http") {
			continue
		}
		seen[img] = true
		item := map[string]string{"thumb": s.proxyPath(img), "url": r.URL, "title": r.Title}
		if full := r.ImgSrc; strings.HasPrefix(full, "https://") && full != img && len(full) < 2000 {
			item["full"] = s.proxyPath(full) // the full-size picture, for the zoom view
		}
		out = append(out, item)
		if len(out) == 8 {
			break
		}
	}
	return out
}

func (s *Server) handleImage(w http.ResponseWriter, r *http.Request) {
	u, sig := r.URL.Query().Get("u"), r.URL.Query().Get("s")
	if s.images == nil || u == "" || !hmac.Equal([]byte(sig), []byte(s.imageSig(u))) {
		http.NotFound(w, r)
		return
	}
	select {
	case s.imgSem <- struct{}{}:
		defer func() { <-s.imgSem }()
	case <-time.After(5 * time.Second):
		w.Header().Set("Retry-After", "5")
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	case <-r.Context().Done():
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	b, ct, err := s.images.Image(ctx, u)
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if err != nil {
		h.Set("Cache-Control", "public, max-age=3600") // a broken image stays broken for a while: don't refetch it per reader
		http.Error(w, "no image", http.StatusNotFound)
		return
	}
	h.Set("Content-Type", ct)
	h.Set("Cache-Control", "public, max-age=604800, immutable") // cloudflare caches it; the url is the signed source url
	h.Set("Content-Disposition", "inline")
	_, _ = w.Write(b)
}
