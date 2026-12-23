package manyfold

import (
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
	srv      *httptest.Server
	signIns  int
	refuse   bool   // sign-ins fail
	valid    string // the token accepted; "" for whichever was issued last
	issued   string
	lastQ    string
	fileType string // served for any picture
	file     []byte
}

const pngHead = "\x89PNG\r\n\x1a\n"

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{fileType: "image/png", file: []byte(pngHead + strings.Repeat("x", 2000))}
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
		_, _ = w.Write([]byte(`{"name":"Shelf base","hasPart":[
			{"@id":"http://unreachable.invalid/models/abc123/model_files/pic","name":"Photo","encodingFormat":"image/png"},
			{"@id":"http://unreachable.invalid/models/abc123/model_files/raw","name":"Base","encodingFormat":"model/stl"},
			{"@id":"http://unreachable.invalid/models/abc123/model_files/old","name":"Shelf Base   2026 10 02 101500   Trident","encodingFormat":"model/3mf"},
			{"@id":"http://unreachable.invalid/models/abc123/model_files/new","name":"Shelf Base   2026 12 22 184621   P3c","encodingFormat":"model/3mf"}],
			"preview_file":{"@id":"http://unreachable.invalid/models/abc123/model_files/raw"}}`))
	}))
	mux.HandleFunc("GET /models/abc123/model_files/raw", api(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"encodingFormat":"model/stl","contentUrl":"http://unreachable.invalid/models/abc123/raw/shelf%20base.stl"}`))
	}))
	mux.HandleFunc("GET /models/abc123/model_files/raw.stl", api(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("derivative") != "render" {
			t.Errorf("derivative = %q", r.URL.Query().Get("derivative"))
		}
		w.Header().Set("Content-Type", f.fileType)
		_, _ = w.Write(f.file)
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
	f := newFake(t)
	c := f.client()
	b, typ, err := c.Picture(context.Background(), "abc123")
	if err != nil || typ != "image/png" || string(b) != string(f.file) {
		t.Fatalf("picture: %d bytes, %q, %v", len(b), typ, err)
	}
	for name, file := range map[string][]byte{
		"the model itself": []byte("solid base\n" + strings.Repeat("facet ", 400)),
		"html":             []byte("<html><script>alert(1)</script></html>"),
		"empty":            nil,
		"too large":        append([]byte(pngHead), make([]byte, maxPicture)...),
	} {
		f.file = file
		if _, _, err := c.Picture(context.Background(), "abc123"); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", name, err)
		}
	}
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
