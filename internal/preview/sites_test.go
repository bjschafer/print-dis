package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// siteFetcher answers for both sites' APIs. Any model but 42 does not exist.
func siteFetcher(t *testing.T) *Fetcher {
	t.Helper()
	img := pngBytes(t)
	mux := http.NewServeMux()
	s := serve(t, mux)
	mux.HandleFunc("POST /graphql/", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Variables struct{ ID string } }
		if strings.HasPrefix(r.UserAgent(), "Go-http-client") {
			http.Error(w, "browser check", http.StatusForbidden)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		if in.Variables.ID != "42" {
			_, _ = w.Write([]byte(`{"data":{"print":null}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"print":{"name":" Cable  clip ","image":{"filePath":"media/prints/42/my clip.v2.jpg"}}}}`))
	})
	mux.HandleFunc("GET /media/prints/42/thumbs/inside/1280x960/jpg/my clip.v2.webp", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(img)
	})
	mux.HandleFunc("GET /design/{id}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("id") {
		case "42":
			_, _ = w.Write([]byte(`{"id":42,"title":"Lens cap","coverUrl":"` + s.URL + `/cover.jpg"}`))
		case "43":
			_, _ = w.Write([]byte(`{"id":43,"title":"No cover","coverUrl":""}`))
		case "44":
			http.Error(w, `{"code":404}`, http.StatusNotFound)
		default: // what the real one says for many missing models
			_, _ = w.Write([]byte(`{"id":0,"title":"","coverUrl":""}`))
		}
	})
	mux.HandleFunc("GET /cover.jpg", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "x-oss-process=image/resize,w_1000/format,webp" {
			t.Errorf("cover not resized: %q", r.URL.RawQuery)
		}
		_, _ = w.Write(img)
	})
	f := local()
	f.apis = siteAPIs{printables: s.URL + "/graphql/", printablesMedia: s.URL + "/", makerWorld: s.URL + "/design/"}
	return f
}

func TestSiteLookups(t *testing.T) {
	f, img := siteFetcher(t), pngBytes(t)
	for _, tt := range []struct {
		link, title string
		image       bool
	}{
		{"https://www.printables.com/model/42-cable-clip", "Cable clip", true},
		{"https://printables.com/model/42", "Cable clip", true},
		{"https://www.printables.com/cs/model/42-cable-clip/files", "Cable clip", true},
		{"https://makerworld.com/en/models/42-lens-cap?from=search#profileId-7", "Lens cap", true},
		{"https://makerworld.com/models/42", "Lens cap", true},
		{"https://makerworld.com/en/models/43", "No cover", false},
	} {
		p, err := f.Fetch(context.Background(), tt.link)
		if err != nil {
			t.Errorf("%s: %v", tt.link, err)
			continue
		}
		if p.Title != tt.title || (p.Image != nil) != tt.image || (tt.image && !bytes.Equal(p.Image, img)) {
			t.Errorf("%s: title %q, %d image bytes", tt.link, p.Title, len(p.Image))
		}
	}
}

func TestSiteLookupMissingModels(t *testing.T) {
	f := siteFetcher(t)
	for _, link := range []string{"https://www.printables.com/model/1", "https://makerworld.com/en/models/1"} {
		if p, err := f.Fetch(context.Background(), link); !errors.Is(err, ErrNothing) {
			t.Errorf("%s: %+v, %v", link, p, err)
		}
	}
	if p, err := f.Fetch(context.Background(), "https://makerworld.com/en/models/44"); err == nil {
		t.Errorf("API 404: %+v", p)
	}
}
