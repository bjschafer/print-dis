package web

import (
	"net/http"
	"testing"
)

// TestStaticVersioned: pages link static files by content version and that
// URL is cached for good, while a bare or stale URL is checked each time, so
// a deploy's new script reaches browsers at once.
func TestStaticVersioned(t *testing.T) {
	h := newHarness(t)
	_, body := h.get("/")
	current, err := staticURL("app.js")
	if err != nil {
		t.Fatal(err)
	}
	h.mustContain(body, `src="`+current+`"`)
	for _, tt := range []struct{ path, cache string }{
		{current, "public, max-age=31536000, immutable"},
		{"/static/app.js", "no-cache"},
		{"/static/app.js?v=old", "no-cache"},
	} {
		res, err := h.c.Get(h.srv.URL + tt.path)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != tt.cache {
			t.Errorf("%s: %d, Cache-Control %q, want %q", tt.path, res.StatusCode, res.Header.Get("Cache-Control"), tt.cache)
		}
	}
	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/static/app.js", nil)
	req.Header.Set("If-None-Match", `"`+staticVersions["app.js"]+`"`)
	res, err := h.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNotModified {
		t.Errorf("revalidating unchanged app.js: %d, want 304", res.StatusCode)
	}
}
