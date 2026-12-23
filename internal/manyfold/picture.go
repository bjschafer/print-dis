package manyfold

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

const (
	fileTimeout = 30 * time.Second
	max3MF      = 64 << 20
	// maxPictureTries is how many of a model's files are tried for a picture.
	maxPictureTries = 4

	keepPicture     = time.Hour
	maxKept         = 64
	maxKeptPicBytes = 512 << 10
)

var pictureTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true}

// slicerPictures are where Bambu Studio and OrcaSlicer (and then others)
// keep pictures in a 3MF, best first: the cover, which may be a photo; the
// first plate; the standard thumbnail.
var slicerPictures = []string{
	"Auxiliaries/.thumbnails/thumbnail_3mf.png",
	"Metadata/plate_1.png",
	"Metadata/thumbnail.png",
}

type picture struct {
	data []byte
	typ  string
	at   time.Time
}

// Picture returns a model's picture and its content type, from the first of
// its files that has one, or ErrNotFound.
func (c *Client) Picture(ctx context.Context, id string) ([]byte, string, error) {
	c.picMu.Lock()
	p, ok := c.pictures[id]
	c.picMu.Unlock()
	if ok && c.now().Sub(p.at) < keepPicture {
		return p.data, p.typ, nil
	}
	d, err := c.Model(ctx, id)
	if err != nil {
		return nil, "", err
	}
	for _, fid := range d.pictures {
		b, typ, err := c.filePicture(ctx, id, fid)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		if len(b) <= maxKeptPicBytes {
			c.picMu.Lock()
			if len(c.pictures) >= maxKept {
				clear(c.pictures)
			}
			c.pictures[id] = picture{b, typ, c.now()}
			c.picMu.Unlock()
		}
		return b, typ, nil
	}
	return nil, "", ErrNotFound
}

// filePicture returns the picture of one file: an image itself, Manyfold's
// render of a model, or the picture a slicer put in a 3MF.
func (c *Client) filePicture(ctx context.Context, modelID, fileID string) ([]byte, string, error) {
	file := "/models/" + modelID + "/model_files/" + fileID
	var body struct {
		ContentURL string `json:"contentUrl"`
		Encoding   string `json:"encodingFormat"`
	}
	if err := c.getJSON(ctx, file, nil, &body); err != nil {
		return nil, "", err
	}
	// The file is served by its extension, which has to be in lower case.
	u, err := url.Parse(body.ContentURL)
	if err != nil {
		return nil, "", fmt.Errorf("manyfold %s: bad contentUrl: %w", file, err)
	}
	ext := strings.ToLower(path.Ext(u.Path))
	if !extRe.MatchString(ext) {
		return nil, "", ErrNotFound
	}
	if ext == ".3mf" {
		select {
		case c.one3MF <- struct{}{}:
			defer func() { <-c.one3MF }()
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	derivative := "render"
	if strings.HasPrefix(body.Encoding, "image/") {
		derivative = "preview"
	}
	res, err := c.get(ctx, c.files, file+ext, url.Values{"derivative": {derivative}}, "")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = res.Body.Close() }()
	// With no such derivative Manyfold sends the original, which may be a
	// large model: look at the first bytes before reading the rest.
	head := make([]byte, 512)
	n, err := io.ReadFull(res.Body, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, "", fmt.Errorf("manyfold %s: %w", file, err)
	}
	head = head[:n]
	typ := http.DetectContentType(head)
	limit := maxPicture
	is3MF := ext == ".3mf" && typ == "application/zip"
	if is3MF {
		limit = max3MF
	} else if !pictureTypes[typ] {
		return nil, "", ErrNotFound
	}
	if res.ContentLength > int64(limit) {
		return nil, "", ErrNotFound
	}
	var buf bytes.Buffer
	buf.Grow(int(max(res.ContentLength, 0)) + bytes.MinRead)
	buf.Write(head)
	if _, err := buf.ReadFrom(io.LimitReader(res.Body, int64(limit-n+1))); err != nil {
		return nil, "", fmt.Errorf("manyfold %s: %w", file, err)
	}
	if buf.Len() > limit {
		return nil, "", ErrNotFound
	}
	if is3MF {
		return slicerPicture(buf.Bytes())
	}
	return buf.Bytes(), typ, nil
}

// slicerPicture returns the picture inside a 3MF. One that cannot be read
// counts as having none.
func slicerPicture(b []byte) ([]byte, string, error) {
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, "", ErrNotFound
	}
	for _, name := range slicerPictures {
		f, err := z.Open(name)
		if err != nil {
			continue
		}
		img, err := io.ReadAll(io.LimitReader(f, maxPicture+1))
		_ = f.Close()
		if typ := http.DetectContentType(img); err == nil && len(img) <= maxPicture && pictureTypes[typ] {
			return img, typ, nil
		}
	}
	return nil, "", ErrNotFound
}
