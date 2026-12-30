package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
)

// Printables and MakerWorld put their pages behind a browser check, which
// answers a server with a 403. Their APIs answer anyone, so links to a model
// on either are looked up there instead.

const maxAPIBytes = 1 << 20

type siteAPIs struct {
	printables, printablesMedia, makerWorld string
}

var publicAPIs = siteAPIs{
	printables:      "https://api.printables.com/graphql/",
	printablesMedia: "https://media.printables.com/",
	makerWorld:      "https://api.bambulab.com/v1/design-service/design/",
}

var (
	printablesModel = regexp.MustCompile(`/model/(\d+)`)
	makerWorldModel = regexp.MustCompile(`/models/(\d+)`)
)

// siteLookup returns the lookup to use for a model on a site that blocks page
// fetches, or nil when u's page should be read as usual.
func (f *Fetcher) siteLookup(u *url.URL) func(context.Context) (*Preview, error) {
	var pattern *regexp.Regexp
	var lookup func(context.Context, string) (*Preview, error)
	switch strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.") {
	case "printables.com":
		pattern, lookup = printablesModel, f.fetchPrintables
	case "makerworld.com":
		pattern, lookup = makerWorldModel, f.fetchMakerWorld
	default:
		return nil
	}
	m := pattern.FindStringSubmatch(u.Path)
	if m == nil {
		return nil
	}
	return func(ctx context.Context) (*Preview, error) { return lookup(ctx, m[1]) }
}

func (f *Fetcher) fetchPrintables(ctx context.Context, id string) (*Preview, error) {
	query, err := json.Marshal(map[string]any{
		"query":     "query($id: ID!) { print(id: $id) { name image { filePath } } }",
		"variables": map[string]string{"id": id},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.apis.printables, bytes.NewReader(query))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	var out struct {
		Data struct {
			Print struct {
				Name  string
				Image struct{ FilePath string }
			}
		}
	}
	if err := f.getJSON(req, &out); err != nil {
		return nil, err
	}
	image := ""
	if p := out.Data.Print.Image.FilePath; p != "" {
		// The original is often several megabytes. The site keeps a WebP copy
		// beside it, in a folder named after the original's extension.
		dir, file := path.Split(p)
		ext := path.Ext(file)
		thumb := dir + "thumbs/inside/1280x960/" + strings.TrimPrefix(ext, ".") + "/" + strings.TrimSuffix(file, ext) + ".webp"
		image = f.apis.printablesMedia + (&url.URL{Path: thumb}).EscapedPath()
	}
	return f.sitePreview(ctx, out.Data.Print.Name, image)
}

func (f *Fetcher) fetchMakerWorld(ctx context.Context, id string) (*Preview, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.apis.makerWorld+id, nil)
	if err != nil {
		return nil, err
	}
	var out struct{ Title, CoverURL string }
	if err := f.getJSON(req, &out); err != nil {
		return nil, err
	}
	image := ""
	if u, err := url.Parse(out.CoverURL); err == nil && checkScheme(u) == nil {
		u.RawQuery = "x-oss-process=image/resize,w_1000/format,webp"
		image = u.String()
	}
	return f.sitePreview(ctx, out.Title, image)
}

// sitePreview downloads image, when there is one, to go with title.
func (f *Fetcher) sitePreview(ctx context.Context, title, image string) (*Preview, error) {
	p := &Preview{Title: cleanTitle(title)}
	if image != "" {
		p.Image, p.ImageType = f.fetchImage(ctx, image)
	}
	if p.Title == "" && p.Image == nil {
		return nil, ErrNothing
	}
	return p, nil
}

func (f *Fetcher) getJSON(req *http.Request, out any) error {
	// Printables refuses Go's own.
	req.Header.Set("User-Agent", userAgent)
	res, err := f.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("preview: %s answered %s", req.URL.Hostname(), res.Status)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxAPIBytes)).Decode(out); err != nil {
		return fmt.Errorf("preview: %s: %w", req.URL.Hostname(), err)
	}
	return nil
}
