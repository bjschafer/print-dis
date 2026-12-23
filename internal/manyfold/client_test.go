package manyfold

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fake is a Manyfold with one model. Like the real one behind a proxy, it
// calls itself by a host nobody can reach, and it answers a request for a
// picture it does not have with the original file.
type fake struct {
	srv     *httptest.Server
	signIns int
	refuse  bool   // sign-ins fail
	valid   string // the token accepted; "" for whichever was issued last
	issued  string
	lastQ   string
	preview string            // the file set as the model's preview
	photo   string            // the photo's type
	files   map[string][]byte // what asking for a file's picture gets
}

const pngHead = "\x89PNG\r\n\x1a\n"

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{photo: "image/png"}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		f.signIns++
		if f.refuse || r.PostFormValue("client_id") != "id" || r.PostFormValue("client_secret") != "secret" || r.PostFormValue("scope") != "public read" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
			return
		}
		f.issued = fmt.Sprintf("tok%d", f.signIns)
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"expires_in":7200}`, f.issued)
	})
	api := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			want := f.valid
			if want == "" {
				want = f.issued
			}
			if r.Header.Get("Authorization") != "Bearer "+want {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET /models", api(func(w http.ResponseWriter, r *http.Request) {
		f.lastQ = r.URL.Query().Get("q")
		_, _ = w.Write([]byte(`{"totalItems":40,"member":[
			{"@id":"http://unreachable.invalid/models/abc123","name":"Shelf base"},
			{"@id":"http://unreachable.invalid/creators/nope","name":"Not a model"}]}`))
	}))
	mux.HandleFunc("GET /models/abc123", api(func(w http.ResponseWriter, _ *http.Request) {
		preview := ""
		if f.preview != "" {
			preview = `,"preview_file":{"@id":"http://unreachable.invalid/models/abc123/model_files/` + f.preview + `"}`
		}
		_, _ = w.Write([]byte(`{"name":"Shelf base","hasPart":[
			{"@id":"http://unreachable.invalid/models/abc123/model_files/pic","name":"Photo","encodingFormat":"` + f.photo + `"},
			{"@id":"http://unreachable.invalid/models/abc123/model_files/raw","name":"Base","encodingFormat":"model/stl"},
			{"@id":"http://unreachable.invalid/models/abc123/model_files/old","name":"Shelf Base   2026 10 02 101500   Trident","encodingFormat":"model/3mf"},
			{"@id":"http://unreachable.invalid/models/abc123/model_files/new","name":"Shelf Base   2026 12 22 184621   P3c","encodingFormat":"model/3mf"}]` + preview + `}`))
	}))
	// Like the real one, it only knows extensions in lower case, whatever
	// the file on disk is called.
	names := map[string][2]string{"pic": {"image/png", "photo.png"}, "raw": {"model/stl", "shelf%20base.STL"},
		"old": {"model/3mf", "old.3mf"}, "new": {"model/3mf", "new.3mf"}}
	mux.HandleFunc("GET /models/abc123/model_files/{file}", api(func(w http.ResponseWriter, r *http.Request) {
		id, ext, isFile := strings.Cut(r.PathValue("file"), ".")
		n, ok := names[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if !isFile {
			_, _ = fmt.Fprintf(w, `{"encodingFormat":%q,"contentUrl":"http://unreachable.invalid/models/abc123/raw/%s"}`, n[0], n[1])
			return
		}
		if !strings.HasSuffix(strings.ToLower(n[1]), "."+ext) {
			w.WriteHeader(http.StatusNotAcceptable)
			return
		}
		want := "render"
		if id == "pic" {
			want = "preview"
		}
		if got := r.URL.Query().Get("derivative"); got != want {
			t.Errorf("%s: derivative = %q, want %q", id, got, want)
		}
		_, _ = w.Write(f.files[id])
	}))
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) client() *Client { return New(f.srv.URL+"/", "id", "secret") }

func TestSearchQuery(t *testing.T) {
	for in, want := range map[string]string{
		"":        "",
		" -- ":    "",
		"shelf":   `("shelf" or filename ~ "shelf")`,
		"or":      `("or" or filename ~ "or")`,
		"a@b.com": `("a" or filename ~ "a") ("b" or filename ~ "b") ("com" or filename ~ "com")`,
		`x" or (`: `("x" or filename ~ "x") ("or" or filename ~ "or")`,
		"café 2x": `("café" or filename ~ "café") ("2x" or filename ~ "2x")`,
	} {
		if got := searchQuery(in); got != want {
			t.Errorf("%q: got %s, want %s", in, got, want)
		}
	}
}

func TestSearch(t *testing.T) {
	f := newFake(t)
	c := f.client()
	res, err := c.Search(context.Background(), "shelf")
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 40 || len(res.Models) != 1 || res.Models[0] != (Model{"abc123", "Shelf base"}) {
		t.Errorf("results = %+v", res)
	}
	if f.lastQ != `("shelf" or filename ~ "shelf")` {
		t.Errorf("q = %s", f.lastQ)
	}
	// Nothing to look for asks nothing, rather than listing everything.
	f.lastQ = ""
	if res, err := c.Search(context.Background(), " ?"); err != nil || len(res.Models) != 0 || f.lastQ != "" {
		t.Errorf("empty search: %+v, %v, asked %q", res, err, f.lastQ)
	}
	if f.signIns != 1 {
		t.Errorf("%d sign-ins, want 1", f.signIns)
	}
}

func TestModel(t *testing.T) {
	c := newFake(t).client()
	m, err := c.Model(context.Background(), "abc123")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range m.Files {
		got = append(got, f.ID)
	}
	// Newest print first, undated last, no pictures.
	if m.Name != "Shelf base" || strings.Join(got, " ") != "new old raw" || m.Files[0].Name != "Shelf Base 2026 12 22 184621 P3c" {
		t.Errorf("model = %+v", m)
	}
	for _, id := range []string{"gone", "../users", "abc123/model_files/raw", ""} {
		if _, err := c.Model(context.Background(), id); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q: err = %v, want ErrNotFound", id, err)
		}
	}
}

func TestPicture(t *testing.T) {
	png := func(s string) []byte { return []byte(pngHead + s) }
	stl := []byte("solid base\n" + strings.Repeat("facet ", 400))
	tests := []struct {
		name    string
		preview string // file id, "" for none
		photo   string // the photo's type
		files   map[string][]byte
		want    string // after the PNG header; "" for no picture
	}{
		{"render of the preview", "raw", "image/png", map[string][]byte{"raw": png("render"), "pic": png("photo")}, "render"},
		{"preview is the photo", "pic", "image/png", map[string][]byte{"raw": png("render"), "pic": png("photo")}, "photo"},
		// What print-vault uploads: no preview set, and no render.
		{"no preview, a photo", "", "image/png", map[string][]byte{"raw": stl, "pic": png("photo")}, "photo"},
		{"newest 3mf's plate", "", "image/tiff", map[string][]byte{
			"new": zipOf(t, "3D/3dmodel.model", "<model/>", "Metadata/plate_2.png", pngHead+"two", "Metadata/plate_1.png", pngHead+"one"),
			"old": zipOf(t, "Metadata/plate_1.png", pngHead+"older"), "raw": png("render")}, "one"},
		{"3mf's cover beats its plate", "new", "image/tiff", map[string][]byte{
			"new": zipOf(t, "Metadata/plate_1.png", pngHead+"one", "Auxiliaries/.thumbnails/thumbnail_3mf.png", pngHead+"cover")}, "cover"},
		{"preview without a render", "raw", "image/tiff", map[string][]byte{"raw": stl, "new": zipOf(t, "Metadata/plate_1.png", pngHead+"one")}, "one"},
		{"3mf without pictures", "", "image/tiff", map[string][]byte{"new": zipOf(t, "3D/3dmodel.model", "<model/>"), "raw": png("render")}, "render"},
		{"3mf lying about its picture", "new", "image/tiff", map[string][]byte{"new": zipOf(t, "Metadata/plate_1.png", "<html><script>")}, ""},
		{"broken 3mf", "new", "image/tiff", map[string][]byte{"new": []byte("PK\x03\x04 nope")}, ""},
		{"only the model itself", "raw", "image/tiff", map[string][]byte{"raw": stl}, ""},
		{"html", "raw", "image/tiff", map[string][]byte{"raw": []byte("<html><script>alert(1)</script></html>")}, ""},
		{"empty", "raw", "image/tiff", map[string][]byte{"raw": {}}, ""},
		{"too large", "raw", "image/tiff", map[string][]byte{"raw": append(png(""), make([]byte, maxPicture)...)}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.preview, f.photo, f.files = tt.preview, tt.photo, tt.files
			b, typ, err := f.client().Picture(context.Background(), "abc123")
			if tt.want == "" {
				if !errors.Is(err, ErrNotFound) {
					t.Errorf("err = %v, want ErrNotFound (got %q)", err, b)
				}
				return
			}
			if err != nil || typ != "image/png" || string(b) != pngHead+tt.want {
				t.Errorf("got %q, %q, %v; want %q", b, typ, err, tt.want)
			}
		})
	}
}

// A picture is kept for a while, since getting it can mean fetching a whole
// 3MF.
func TestPictureKept(t *testing.T) {
	f := newFake(t)
	f.files = map[string][]byte{"new": zipOf(t, "Metadata/plate_1.png", pngHead+"one")}
	c := f.client()
	now := time.Now()
	c.now = func() time.Time { return now }
	get := func() string {
		b, _, err := c.Picture(context.Background(), "abc123")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimPrefix(string(b), pngHead)
	}
	get()
	f.files = map[string][]byte{"new": zipOf(t, "Metadata/plate_1.png", pngHead+"two")}
	if got := get(); got != "one" {
		t.Errorf("within the hour: %q", got)
	}
	now = now.Add(keepPicture)
	if got := get(); got != "two" {
		t.Errorf("later: %q", got)
	}
}

// zipOf makes a zip of name, contents pairs.
func zipOf(t *testing.T, kv ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for i := 0; i < len(kv); i += 2 {
		w, err := z.Create(kv[i])
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(kv[i+1]))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestSignsInAgain(t *testing.T) {
	f := newFake(t)
	c := f.client()
	now := time.Now()
	c.now = func() time.Time { return now }
	search := func() error { _, err := c.Search(context.Background(), "x"); return err }
	if err := search(); err != nil {
		t.Fatal(err)
	}
	// Manyfold forgot the token.
	f.issued = "someone else's"
	if err := search(); err != nil || f.signIns != 2 {
		t.Errorf("after a 401: %v, %d sign-ins", err, f.signIns)
	}
	// It is about to expire.
	now = now.Add(2*time.Hour - time.Minute)
	if err := search(); err != nil || f.signIns != 3 {
		t.Errorf("near expiry: %v, %d sign-ins", err, f.signIns)
	}
	// New tokens are refused too: try one more, then stop asking for a while.
	f.valid = "never"
	for range 2 {
		if search() == nil {
			t.Error("a search worked with a refused token")
		}
	}
	if f.signIns != 4 {
		t.Errorf("%d sign-ins, want 4", f.signIns)
	}
	f.valid = ""
	now = now.Add(failBackoff)
	if err := search(); err != nil {
		t.Errorf("after the pause: %v", err)
	}
}

func TestSignInRefused(t *testing.T) {
	f := newFake(t)
	f.refuse = true
	c := f.client()
	now := time.Now()
	c.now = func() time.Time { return now }
	for range 3 {
		if _, err := c.Search(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "invalid_client") {
			t.Fatalf("err = %v", err)
		}
	}
	if f.signIns != 1 {
		t.Errorf("%d sign-ins, want 1", f.signIns)
	}
	f.refuse = false
	now = now.Add(failBackoff)
	if _, err := c.Search(context.Background(), "x"); err != nil {
		t.Errorf("after the pause: %v", err)
	}
}

func TestDown(t *testing.T) {
	f := newFake(t)
	c := f.client()
	f.srv.Close()
	if _, err := c.Search(context.Background(), "x"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
}
