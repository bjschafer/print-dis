// Package manyfold is a read-only client for a Manyfold library's v0 API:
// search models, list a model's files, fetch its picture. print-dis never
// writes to Manyfold.
package manyfold

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	timeout     = 5 * time.Second
	failBackoff = 30 * time.Second
	// tokenMargin renews a token this long before it expires.
	tokenMargin = 2 * time.Minute
	maxJSON     = 4 << 20
	maxPicture  = 5 << 20
	maxWords    = 8

	// MaxResults is how many models one search returns.
	MaxResults = 12

	apiType = "application/vnd.manyfold.v0+json"
)

// ErrNotFound means Manyfold has no such model, or the model has no picture.
var ErrNotFound = errors.New("manyfold: not found")

// Model is one model in the library.
type Model struct {
	ID   string
	Name string
}

// File is one of a model's files that is not a picture.
type File struct {
	ID   string
	Name string // as Manyfold tidies it, not the filename
}

// Detail is a model with its files.
type Detail struct {
	Model
	Files     []File
	previewID string
}

// Results is the first page of a search.
type Results struct {
	Models []Model
	Total  int
}

// Client reads from one Manyfold instance. It is safe for concurrent use.
type Client struct {
	base, id, secret string
	hc               *http.Client
	now              func() time.Time

	mu       sync.Mutex
	token    string
	expires  time.Time
	lastErr  error
	failedAt time.Time
}

// New returns a client for the Manyfold at baseURL, signing in as an OAuth
// application with the public and read scopes.
func New(baseURL, clientID, clientSecret string) *Client {
	return &Client{
		base: strings.TrimRight(baseURL, "/"), id: clientID, secret: clientSecret,
		hc: &http.Client{
			Timeout: timeout,
			// Nothing here needs a redirect, and following one could take
			// the token somewhere else.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now: time.Now,
	}
}

// ModelURL is a model's page in Manyfold.
func (c *Client) ModelURL(id string) string { return c.base + "/models/" + url.PathEscape(id) }

// FileURL is a file's page in Manyfold.
func (c *Client) FileURL(modelID, fileID string) string {
	return c.ModelURL(modelID) + "/model_files/" + url.PathEscape(fileID)
}

// Search returns the models matching every word of q, by name, caption, tag,
// creator, collection or the name of a file.
func (c *Client) Search(ctx context.Context, q string) (Results, error) {
	query := searchQuery(q)
	if query == "" {
		return Results{}, nil
	}
	var body struct {
		TotalItems int `json:"totalItems"`
		Member     []struct {
			ID   string `json:"@id"`
			Name string `json:"name"`
		} `json:"member"`
	}
	if err := c.getJSON(ctx, "/models", url.Values{"q": {query}}, &body); err != nil {
		return Results{}, err
	}
	out := Results{Total: body.TotalItems}
	for _, m := range body.Member {
		if id := idIn(modelIDRe, m.ID); id != "" && len(out.Models) < MaxResults {
			out.Models = append(out.Models, Model{ID: id, Name: m.Name})
		}
	}
	return out, nil
}

// searchQuery turns what someone typed into Manyfold's search language.
// Manyfold leaves filenames out of a plain search, so each word asks for
// them. Only letters and digits are kept, and quoted, so nothing typed is
// read as an operator, a link or a fediverse address.
func searchQuery(q string) string {
	words := strings.FieldsFunc(q, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})
	words = words[:min(len(words), maxWords)]
	for i, w := range words {
		words[i] = `("` + w + `" or filename ~ "` + w + `")`
	}
	return strings.Join(words, " ")
}

// Model returns one model and its files: those print-vault filed, which carry
// the date they were printed, newest first, then the rest by name.
func (c *Client) Model(ctx context.Context, id string) (*Detail, error) {
	if !idRe.MatchString(id) {
		return nil, ErrNotFound
	}
	var body struct {
		Name    string `json:"name"`
		HasPart []struct {
			ID       string `json:"@id"`
			Name     string `json:"name"`
			Encoding string `json:"encodingFormat"`
		} `json:"hasPart"`
		Preview struct {
			ID string `json:"@id"`
		} `json:"preview_file"`
	}
	if err := c.getJSON(ctx, "/models/"+id, nil, &body); err != nil {
		return nil, err
	}
	d := &Detail{Model: Model{ID: id, Name: body.Name}, previewID: idIn(fileIDRe, body.Preview.ID)}
	for _, p := range body.HasPart {
		fid := idIn(fileIDRe, p.ID)
		if fid == "" || strings.HasPrefix(p.Encoding, "image/") {
			continue
		}
		d.Files = append(d.Files, File{ID: fid, Name: strings.Join(strings.Fields(p.Name), " ")})
	}
	slices.SortStableFunc(d.Files, func(a, b File) int {
		if c := strings.Compare(printedAt(b.Name), printedAt(a.Name)); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return d, nil
}

// printedAtRe is the date and time print-vault puts in a filename, with
// whatever Manyfold made of its punctuation.
var printedAtRe = regexp.MustCompile(`\b(\d{4})\W(\d\d)\W(\d\d)\W(\d{6})\b`)

func printedAt(name string) string { return printedAtRe.FindString(name) }

// Picture returns a model's picture and its content type: the image chosen as
// its preview, or Manyfold's render of the file that is.
func (c *Client) Picture(ctx context.Context, id string) ([]byte, string, error) {
	d, err := c.Model(ctx, id)
	if err != nil {
		return nil, "", err
	}
	if d.previewID == "" {
		return nil, "", ErrNotFound
	}
	file := "/models/" + id + "/model_files/" + d.previewID
	var body struct {
		ContentURL string `json:"contentUrl"`
		Encoding   string `json:"encodingFormat"`
	}
	if err := c.getJSON(ctx, file, nil, &body); err != nil {
		return nil, "", err
	}
	// Images are served by the extension of the original file.
	u, err := url.Parse(body.ContentURL)
	if err != nil {
		return nil, "", fmt.Errorf("manyfold %s: bad contentUrl: %w", file, err)
	}
	ext := path.Ext(u.Path)
	if !extRe.MatchString(ext) {
		return nil, "", ErrNotFound
	}
	derivative := "render"
	if strings.HasPrefix(body.Encoding, "image/") {
		derivative = "preview"
	}
	res, err := c.get(ctx, file+ext, url.Values{"derivative": {derivative}}, "")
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
	typ := http.DetectContentType(head[:n])
	if !pictureTypes[typ] {
		return nil, "", ErrNotFound
	}
	rest, err := io.ReadAll(io.LimitReader(res.Body, maxPicture))
	if err != nil {
		return nil, "", fmt.Errorf("manyfold %s: %w", file, err)
	}
	if n+len(rest) > maxPicture {
		return nil, "", ErrNotFound
	}
	return append(head[:n], rest...), typ, nil
}

var pictureTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true}

// Links in Manyfold's answers are only read for the ids in them, never
// followed: their host is whatever Manyfold thinks it is called.
var (
	idRe      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	modelIDRe = regexp.MustCompile(`/models/([A-Za-z0-9_-]{1,64})$`)
	fileIDRe  = regexp.MustCompile(`/model_files/([A-Za-z0-9_-]{1,64})$`)
	extRe     = regexp.MustCompile(`^\.[A-Za-z0-9]{1,10}$`)
)

func idIn(re *regexp.Regexp, link string) string {
	if m := re.FindStringSubmatch(link); m != nil {
		return m[1]
	}
	return ""
}

func (c *Client) getJSON(ctx context.Context, p string, q url.Values, v any) error {
	res, err := c.get(ctx, p, q, apiType)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if err := json.NewDecoder(io.LimitReader(res.Body, maxJSON)).Decode(v); err != nil {
		return fmt.Errorf("manyfold %s: bad response: %w", p, err)
	}
	return nil
}

// get asks for a page with the token, signing in again once if Manyfold no
// longer takes it. The caller closes the body of a nil-error response.
func (c *Client) get(ctx context.Context, p string, q url.Values, accept string) (*http.Response, error) {
	u := c.base + p
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	stale := ""
	for {
		tok, err := c.signIn(ctx, stale)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		res, err := c.hc.Do(req)
		if err != nil {
			return nil, fmt.Errorf("manyfold %s: %w", p, err)
		}
		if res.StatusCode == http.StatusOK {
			return res, nil
		}
		_ = res.Body.Close()
		switch {
		case res.StatusCode == http.StatusNotFound:
			return nil, ErrNotFound
		case res.StatusCode == http.StatusUnauthorized && stale == "":
			stale = tok
			continue
		}
		err = fmt.Errorf("manyfold %s: status %d", p, res.StatusCode)
		if res.StatusCode == http.StatusUnauthorized {
			c.mu.Lock()
			c.token, c.lastErr, c.failedAt = "", err, c.now()
			c.mu.Unlock()
		}
		return nil, err
	}
}

// signIn returns a token other than stale, from cache when it can. Manyfold
// allows ten sign-ins in three minutes, so a failure is replayed for a while
// rather than tried again for every request.
func (c *Client) signIn(ctx context.Context, stale string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && c.token != stale && c.now().Before(c.expires) {
		return c.token, nil
	}
	if c.lastErr != nil && c.now().Sub(c.failedAt) < failBackoff {
		return "", c.lastErr
	}
	// Someone typing on aborts their last search; the sign-in it started is
	// still wanted by the next.
	tok, life, err := c.fetchToken(context.WithoutCancel(ctx))
	if err != nil {
		c.token, c.lastErr, c.failedAt = "", err, c.now()
		return "", err
	}
	c.token, c.expires, c.lastErr = tok, c.now().Add(life-tokenMargin), nil
	return tok, nil
}

func (c *Client) fetchToken(ctx context.Context) (string, time.Duration, error) {
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {c.id},
		"client_secret": {c.secret},
		"scope":         {"public read"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := c.hc.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("manyfold sign-in: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	var body struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
	}
	err = json.NewDecoder(io.LimitReader(res.Body, maxJSON)).Decode(&body)
	if res.StatusCode != http.StatusOK {
		// The error code ("invalid_client", "invalid_scope") says what to fix.
		return "", 0, errors.New(strings.TrimSpace("manyfold sign-in: status " + strconv.Itoa(res.StatusCode) + " " + body.Error))
	}
	if err != nil {
		return "", 0, fmt.Errorf("manyfold sign-in: bad response: %w", err)
	}
	if body.AccessToken == "" {
		return "", 0, errors.New("manyfold sign-in: no token in the response")
	}
	return body.AccessToken, time.Duration(body.ExpiresIn) * time.Second, nil
}
