package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/bjschafer/print-dis/internal/core"
	"github.com/bjschafer/print-dis/internal/manyfold"
	"github.com/bjschafer/print-dis/internal/store"
)

// fakeModels is a ModelLibrary tests can empty or take down.
type fakeModels struct {
	models map[string]string // id -> name
	err    error
}

func (f *fakeModels) Search(_ context.Context, q string) (manyfold.Results, error) {
	var out manyfold.Results
	for id, name := range f.models {
		if q != "" && strings.Contains(strings.ToLower(name), strings.ToLower(q)) {
			out.Models = append(out.Models, manyfold.Model{ID: id, Name: name})
			out.Total++
		}
	}
	return out, f.err
}

func (f *fakeModels) Model(_ context.Context, id string) (*manyfold.Detail, error) {
	if f.err != nil {
		return nil, f.err
	}
	name, ok := f.models[id]
	if !ok {
		return nil, manyfold.ErrNotFound
	}
	return &manyfold.Detail{Model: manyfold.Model{ID: id, Name: name}, Files: []manyfold.File{{ID: "f1", Name: name + " 2026 12 22 184621"}}}, nil
}

func (f *fakeModels) Picture(_ context.Context, id string) ([]byte, string, error) {
	if f.err != nil {
		return nil, "", f.err
	}
	if id != "shelf1" {
		return nil, "", manyfold.ErrNotFound
	}
	return []byte("png"), "image/png", nil
}

func (f *fakeModels) ModelURL(id string) string { return "https://models.example.com/models/" + id }
func (f *fakeModels) FileURL(m, id string) string {
	return f.ModelURL(m) + "/model_files/" + id
}

func modelsHarness(t *testing.T) (*harness, *fakeModels) {
	t.Helper()
	lib := &fakeModels{models: map[string]string{"shelf1": "Collapsing <shelf> base", "stand1": "Headphone stand"}}
	return newHarnessDeps(t, func(d *Deps) { d.Models = lib }), lib
}

func TestPastPrint(t *testing.T) {
	h, lib := modelsHarness(t)
	ann := h.as(h.friend("Ann"))
	ctx := context.Background()

	// A friend searches and files. The name comes from Manyfold, not the form.
	_, body := ann.get("/requests/new")
	ann.mustContain(body, "Printed before?", `hx-get="/models/search"`)
	code, body := ann.get("/models/search?manyfold_q=shelf")
	if code != http.StatusOK {
		t.Fatalf("search: %d", code)
	}
	ann.mustContain(body, `value="shelf1"`, "Collapsing &lt;shelf&gt; base", `src="/models/shelf1/picture"`)
	ann.mustNotContain(body, "Headphone", "models.example.com", "<html")
	code, loc, body := ann.post("/requests", url.Values{"title": {"Shelf"}, "source_url": {"https://example.com/shelf"},
		"manyfold_id": {"shelf1"}, "manyfold_name": {"Evil"}})
	if code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", code, body)
	}
	r := onlyRequest(t, h)
	if r.ManyfoldID != "shelf1" || r.ManyfoldName != "Collapsing <shelf> base" || r.SourceURL == nil {
		t.Fatalf("request = %+v", r)
	}

	// She sees what it is; only the admin gets links and files.
	_, body = ann.get(loc)
	ann.mustContain(body, "<h2>Printed before</h2>", "Collapsing &lt;shelf&gt; base", `value="shelf1" checked`)
	ann.mustNotContain(body, "models.example.com", "/model-files")
	if code, _ := ann.get(loc + "/model-files"); code != http.StatusForbidden {
		t.Errorf("friend's model files: %d", code)
	}
	_, body = h.get(loc)
	h.mustContain(body, `href="https://models.example.com/models/shelf1"`, `hx-get="`+loc+`/model-files"`)
	_, body = h.get(loc + "/model-files")
	h.mustContain(body, `href="https://models.example.com/models/shelf1/model_files/f1"`, "2026 12 22 184621")

	edit := func(id string) (int, string) {
		code, _, body := h.post(loc, url.Values{"title": {"Shelf"}, "source_url": {"https://example.com/shelf"}, "notes": {"for " + id},
			"requester_id": {itoa(r.RequesterID)}, "manyfold_id": {id}})
		return code, body
	}
	linked := func() string { return onlyRequest(t, h).ManyfoldID }

	// With Manyfold down it can still be edited, just not linked elsewhere.
	lib.err = errors.New("connection refused")
	if code, body := edit("shelf1"); code != http.StatusSeeOther || linked() != "shelf1" {
		t.Errorf("edit while down: %d %s, linked to %q", code, body, linked())
	}
	code, body = edit("stand1")
	h.mustContain(body, "can&#39;t be looked up right now")
	if code != http.StatusUnprocessableEntity || linked() != "shelf1" {
		t.Errorf("relink while down: %d, linked to %q", code, linked())
	}
	_, body = h.get(loc + "/model-files")
	h.mustContain(body, "Manyfold can&#39;t be reached right now")
	_, body = ann.get("/models/search?manyfold_q=shelf")
	ann.mustContain(body, "Past prints can't be searched right now")
	lib.err = nil

	code, body = edit("gone")
	h.mustContain(body, "isn&#39;t in the library any more")
	if code != http.StatusUnprocessableEntity || linked() != "shelf1" {
		t.Errorf("unknown model: %d, linked to %q", code, linked())
	}

	// The admin corrects it, then clears it; both are on the record.
	if code, _ := edit("stand1"); code != http.StatusSeeOther || linked() != "stand1" {
		t.Errorf("relink: %d, linked to %q", code, linked())
	}
	if code, _ := edit(""); code != http.StatusSeeOther || linked() != "" {
		t.Errorf("unlink: %d, linked to %q", code, linked())
	}
	evs, err := h.store.ListEvents(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range evs {
		if strings.Contains(e.Body, "past print") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d past print events, want 2", n)
	}
	_, body = h.get(loc)
	h.mustNotContain(body, "<h2>Printed before</h2>")
}

// Without script the Search button re-shows the form with the results, and
// saves nothing.
func TestPastPrintSearchWithoutScript(t *testing.T) {
	h, _ := modelsHarness(t)
	code, _, body := h.post("/requests", url.Values{"title": {"Keep me"}, "manyfold_id": {""}, "manyfold_q": {"stand"}, "manyfold_search": {"1"}})
	if code != http.StatusOK {
		t.Fatalf("new form: %d", code)
	}
	h.mustContain(body, `value="Keep me"`, `value="stand1"`, `name="manyfold_q" value="stand"`)
	if reqs, _ := h.store.ListRequests(context.Background(), store.Filter{}); len(reqs) != 0 {
		t.Fatalf("filed %d requests", len(reqs))
	}

	_, loc, _ := h.post("/requests", url.Values{"title": {"Old"}, "manyfold_id": {"shelf1"}})
	_, _, body = h.post(loc, url.Values{"title": {"New"}, "manyfold_id": {"shelf1"}, "manyfold_q": {"nope"}, "manyfold_search": {"1"}})
	h.mustContain(body, `value="shelf1" checked`, "Nothing called “nope”")
	if r := onlyRequest(t, h); r.Title != "Old" {
		t.Errorf("search saved the edit: %q", r.Title)
	}
}

// A clone split by color keeps the past print on every request, without
// needing Manyfold.
func TestPastPrintCloneAndSplit(t *testing.T) {
	h, lib := modelsHarness(t)
	if code, _, body := h.post("/requests", url.Values{"title": {"Shelf"}, "manyfold_id": {"shelf1"}}); code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", code, body)
	}
	src := onlyRequest(t, h)
	lib.err = errors.New("down")
	_, body := h.get("/requests/new?from=" + itoa(src.ID))
	h.mustContain(body, `value="shelf1" checked`)
	form := colorForm("clone_from", itoa(src.ID), "manyfold_id", "shelf1", "color_0", "c:blue", "color_1", "c:red", "split_colors", "on")
	if code, _, body := h.post("/requests", form); code != http.StatusSeeOther {
		t.Fatalf("clone: %d %s", code, body)
	}
	reqs, err := h.store.ListRequests(context.Background(), store.Filter{})
	if err != nil || len(reqs) != 3 {
		t.Fatalf("%d requests, %v", len(reqs), err)
	}
	for _, r := range reqs {
		if r.ManyfoldID != "shelf1" || r.ManyfoldName == "" {
			t.Errorf("#%d links to %q %q", r.ID, r.ManyfoldID, r.ManyfoldName)
		}
	}
}

func TestModelPicture(t *testing.T) {
	h, _ := modelsHarness(t)
	for id, want := range map[string]string{"shelf1": "image/png", "stand1": "image/svg+xml"} {
		res, err := h.as(h.friend("F" + id)).c.Get(h.srv.URL + "/models/" + id + "/picture")
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != want {
			t.Errorf("%s: %d %s", id, res.StatusCode, res.Header.Get("Content-Type"))
		}
	}
}

// With no Manyfold the form does not offer it, and a request linked before
// keeps its link through an edit.
func TestPastPrintsOff(t *testing.T) {
	h := newHarness(t)
	_, body := h.get("/requests/new")
	h.mustNotContain(body, "manyfold")
	if code, _ := h.get("/models/search?manyfold_q=x"); code != http.StatusNotFound {
		t.Errorf("search: %d", code)
	}
	u, err := h.store.EnsureDevUser(context.Background(), "owner@example.com")
	if err != nil {
		t.Fatal(err)
	}
	r := &core.Request{RequesterID: u.ID, CreatedByID: u.ID, Title: "Shelf", Quantity: 1, Status: core.StatusRequested,
		Timing: core.TimingWhenever, ManyfoldID: "shelf1", ManyfoldName: "Shelf base"}
	if err := h.store.CreateRequest(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	_, body = h.get(requestPath(r.ID))
	h.mustContain(body, "Shelf base")
	h.mustNotContain(body, "/picture", "/model-files")
	h.post(requestPath(r.ID), url.Values{"title": {"Renamed"}, "requester_id": {itoa(u.ID)}})
	if got := onlyRequest(t, h); got.Title != "Renamed" || got.ManyfoldID != "shelf1" {
		t.Errorf("after an edit: %+v", got)
	}
}
