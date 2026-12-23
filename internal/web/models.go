package web

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/bjschafer/print-dis/internal/auth"
	"github.com/bjschafer/print-dis/internal/core"
	"github.com/bjschafer/print-dis/internal/manyfold"
)

// ModelLibrary is where past prints are looked up. *manyfold.Client
// implements it; tests use a fake.
type ModelLibrary interface {
	Search(ctx context.Context, q string) (manyfold.Results, error)
	Model(ctx context.Context, id string) (*manyfold.Detail, error)
	Picture(ctx context.Context, id string) ([]byte, string, error)
	ModelURL(id string) string
	FileURL(modelID, fileID string) string
}

// maxModelFiles is how many of a linked model's files the request page lists.
const maxModelFiles = 8

func (s *Server) modelRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /models/search", s.searchModels)
	mux.HandleFunc("GET /models/{id}/picture", s.modelPicture)
	mux.HandleFunc("GET /requests/{id}/model-files", s.modelFiles)
}

// modelResults is what a search shows under the search box.
type modelResults struct {
	Query  string
	Models []manyfold.Model
	Total  int
	Down   bool
}

func (s *Server) findModels(ctx context.Context, q string) *modelResults {
	res, err := s.Models.Search(ctx, q)
	if err != nil {
		if ctx.Err() == nil { // not just someone typing on
			s.Log.Warn("model search failed", "err", err)
		}
		return &modelResults{Query: q, Down: true}
	}
	return &modelResults{Query: q, Models: res.Models, Total: res.Total}
}

// modelSearchRequested reports whether the form was posted by the past
// prints "Search" button, which without script re-shows the form with the
// results instead of saving.
func modelSearchRequested(r *http.Request) bool { return r.PostFormValue("manyfold_search") != "" }

func (s *Server) searchModels(w http.ResponseWriter, r *http.Request) {
	if s.Models == nil {
		notFound(w)
		return
	}
	if !core.CanSearchModels(auth.UserFrom(r.Context())) {
		forbidden(w)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	q := strings.TrimSpace(r.URL.Query().Get("manyfold_q"))
	s.renderTemplate(w, r, http.StatusOK, "new.html", "model_results", s.findModels(r.Context(), q))
}

// noPicture stands in for a model Manyfold has no picture of.
const noPicture = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="#808080" stroke-linejoin="round"><path d="M12 6l5 2.8v6.4L12 18l-5-2.8V8.8zM7 8.8l5 2.8 5-2.8M12 11.6V18"/></svg>`

// modelPicture relays a model's picture, since friends cannot reach Manyfold.
func (s *Server) modelPicture(w http.ResponseWriter, r *http.Request) {
	if s.Models == nil {
		notFound(w)
		return
	}
	if !core.CanSearchModels(auth.UserFrom(r.Context())) {
		forbidden(w)
		return
	}
	img, typ, err := s.Models.Picture(r.Context(), r.PathValue("id"))
	if err != nil {
		if !errors.Is(err, manyfold.ErrNotFound) && r.Context().Err() == nil {
			s.Log.Warn("model picture failed", "err", err)
		}
		w.Header().Set("Cache-Control", "no-store")
		img, typ = []byte(noPicture), "image/svg+xml"
	} else {
		w.Header().Set("Cache-Control", "private, max-age=86400")
	}
	w.Header().Set("Content-Type", typ)
	_, _ = w.Write(img) //nolint:gosec // G705: typ is from a fixed list of image types, checked against the bytes, and nosniff is set
}

// linkedModel is the model a request page shows as printed before.
type linkedModel struct {
	ID, Name string
	URL      string // its page in Manyfold, for those who can open it
	Picture  bool
}

func (s *Server) linkedModel(u *core.User, req *core.Request) *linkedModel {
	if req.ManyfoldID == "" {
		return nil
	}
	m := &linkedModel{ID: req.ManyfoldID, Name: req.ManyfoldName, Picture: s.Models != nil}
	if s.Models != nil && core.CanOpenModels(u) {
		m.URL = s.Models.ModelURL(req.ManyfoldID)
	}
	return m
}

type modelFileLink struct{ Name, URL string }

// modelFiles is the linked model's files on a request page. The page loads
// it after itself, so a slow Manyfold does not hold it up.
func (s *Server) modelFiles(w http.ResponseWriter, r *http.Request) {
	u, req := s.loadRequest(w, r)
	if req == nil {
		return
	}
	if !core.CanOpenModels(u) {
		forbidden(w)
		return
	}
	if s.Models == nil || req.ManyfoldID == "" {
		notFound(w)
		return
	}
	var v struct {
		Files   []modelFileLink
		More    int
		URL     string
		Problem string
	}
	v.URL = s.Models.ModelURL(req.ManyfoldID)
	m, err := s.Models.Model(r.Context(), req.ManyfoldID)
	switch {
	case errors.Is(err, manyfold.ErrNotFound):
		v.Problem = "This model isn't in Manyfold any more."
	case err != nil:
		s.Log.Warn("listing model files", "request", req.ID, "err", err)
		v.Problem = "Manyfold can't be reached right now, so its files aren't listed."
	default:
		for _, f := range m.Files[:min(len(m.Files), maxModelFiles)] {
			v.Files = append(v.Files, modelFileLink{f.Name, s.Models.FileURL(m.ID, f.ID)})
		}
		v.More = len(m.Files) - len(v.Files)
	}
	w.Header().Set("Cache-Control", "no-store")
	s.renderTemplate(w, r, http.StatusOK, "detail.html", "model_files", v)
}

// applyModel reads the picked model into req. Its name is looked up in
// Manyfold; what the client might post for it is never read. Keeping the
// model a request already has needs no lookup, so it works while Manyfold
// is down.
func (s *Server) applyModel(r *http.Request, req *core.Request, errs *formErrors) {
	if s.Models == nil || !r.PostForm.Has("manyfold_id") {
		return
	}
	id := trimmed(r, "manyfold_id")
	switch id {
	case req.ManyfoldID:
		return
	case "":
		req.ManyfoldID, req.ManyfoldName = "", ""
		return
	}
	m, err := s.Models.Model(r.Context(), id)
	switch {
	case errors.Is(err, manyfold.ErrNotFound):
		errs.add("That past print isn't in the library any more. Pick another, or none.")
	case err != nil:
		s.Log.Warn("looking up a picked model", "err", err)
		errs.add("The past print you picked can't be looked up right now. Try again in a moment, or pick none.")
	default:
		req.ManyfoldID, req.ManyfoldName = m.ID, m.Name
	}
}
