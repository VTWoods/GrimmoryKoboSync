package grimmory

import (
	"context"
	"crypto/tls"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/VTWoods/GrimmoryKoboSync/internal/config"
)

const (
	opdsAcquisitionRelPrefix = "http://opds-spec.org/acquisition"
	maxFeedPages             = 200
	maxNavDepth              = 4
)

// RemoteBook represents a single book entry discovered in a Grimmory OPDS feed.
type RemoteBook struct {
	ID          string
	Title       string
	Author      string
	Format      string // e.g. "kepub", "epub", "pdf", "cbz"
	DownloadURL string
	Version     string
}

// CatalogResult holds the full set of books discovered across the configured OPDS feed(s).
type CatalogResult struct {
	Books []RemoteBook
}

// ProgressFunc reports bytes written and total expected bytes (-1 if unknown).
type ProgressFunc func(written, total int64)

// API abstracts Grimmory OPDS operations for testing.
type API interface {
	FetchCatalog(ctx context.Context) (CatalogResult, error)
	Download(ctx context.Context, book RemoteBook, dst io.Writer, onProgress ProgressFunc) (int64, error)
}

// Client fetches OPDS 1.2 Atom feeds and downloads books from Grimmory over HTTP(S).
type Client struct {
	cfg         config.GrimmoryConfig
	preferKepub bool
	httpClient  *http.Client
}

// NewClient constructs a Grimmory OPDS HTTP client.
func NewClient(cfg config.GrimmoryConfig, preferKepub bool) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.InsecureSkipVerify {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // user opt-in for LAN self-signed certs
	}

	return &Client{
		cfg:         cfg,
		preferKepub: preferKepub,
		httpClient: &http.Client{
			Timeout:   cfg.HTTPTimeout(),
			Transport: transport,
		},
	}
}

// --- Atom / OPDS 1.2 XML structs ---

type atomFeed struct {
	ID      string      `xml:"id"`
	Title   string      `xml:"title"`
	Links   []atomLink  `xml:"link"`
	Entries []atomEntry `xml:"entry"`
}

type atomEntry struct {
	ID      string       `xml:"id"`
	Title   string       `xml:"title"`
	Updated string       `xml:"updated"`
	Authors []atomAuthor `xml:"author"`
	Links   []atomLink   `xml:"link"`
}

type atomAuthor struct {
	Name string `xml:"name"`
}

type atomLink struct {
	Rel   string `xml:"rel,attr"`
	Href  string `xml:"href,attr"`
	Type  string `xml:"type,attr"`
	Title string `xml:"title,attr"`
}

// FetchCatalog crawls the configured Grimmory OPDS feed (following navigation feeds
// when shelves are specified or when opds_url points to the root catalog, and
// following rel="next" pagination links) to return all matching books.
func (c *Client) FetchCatalog(ctx context.Context) (CatalogResult, error) {
	shelfFilter := make(map[string]struct{}, len(c.cfg.Shelves))
	for _, s := range c.cfg.Shelves {
		if trimmed := strings.ToLower(strings.TrimSpace(s)); trimmed != "" {
			shelfFilter[trimmed] = struct{}{}
		}
	}

	feed, err := c.fetchFeed(ctx, c.cfg.OPDSURL)
	if err != nil {
		return CatalogResult{}, err
	}

	booksByID := make(map[string]RemoteBook)
	order := make([]string, 0)
	addBook := func(b RemoteBook) {
		if b.ID == "" || b.DownloadURL == "" {
			return
		}
		if _, exists := booksByID[b.ID]; !exists {
			order = append(order, b.ID)
		}
		booksByID[b.ID] = b
	}

	// If the configured URL is already an acquisition feed, collect all its pages directly.
	if hasAcquisitionEntries(feed) {
		if err := c.collectAcquisitionFeed(ctx, c.cfg.OPDSURL, feed, addBook); err != nil {
			return CatalogResult{}, err
		}
	} else {
		// Navigation feed: resolve target acquisition feed URLs.
		visited := map[string]struct{}{c.cfg.OPDSURL: {}}
		var targetFeeds []string

		if len(shelfFilter) > 0 {
			targetFeeds, err = c.findMatchingShelfFeeds(ctx, c.cfg.OPDSURL, feed, shelfFilter, visited, 0)
			if err != nil {
				return CatalogResult{}, err
			}
			if len(targetFeeds) == 0 {
				return CatalogResult{}, fmt.Errorf("no OPDS shelf/catalog matched configured shelves %v", c.cfg.Shelves)
			}
		} else {
			catalogURL, ok := pickDefaultCatalogLink(c.cfg.OPDSURL, feed)
			if !ok {
				return CatalogResult{}, fmt.Errorf("OPDS navigation feed at %s contained no catalog or book entries", c.cfg.OPDSURL)
			}
			targetFeeds = []string{catalogURL}
		}

		for _, feedURL := range targetFeeds {
			subFeed, err := c.fetchFeed(ctx, feedURL)
			if err != nil {
				return CatalogResult{}, err
			}
			if err := c.collectAcquisitionFeed(ctx, feedURL, subFeed, addBook); err != nil {
				return CatalogResult{}, err
			}
		}
	}

	books := make([]RemoteBook, 0, len(order))
	for _, id := range order {
		books = append(books, booksByID[id])
	}
	return CatalogResult{Books: books}, nil
}

// Download streams a book from Grimmory into dst, reporting byte progress.
func (c *Client) Download(ctx context.Context, book RemoteBook, dst io.Writer, onProgress ProgressFunc) (int64, error) {
	if book.DownloadURL == "" {
		return 0, fmt.Errorf("book %q (%s) has empty download URL", book.Title, book.ID)
	}

	dlURL := c.fixScheme(book.DownloadURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return 0, fmt.Errorf("create download request: %w", err)
	}
	c.applyAuth(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("download %q: %w", book.Title, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return 0, fmt.Errorf("download %q failed with HTTP %d: %s", book.Title, resp.StatusCode, strings.TrimSpace(string(snippet)))
	}

	total := resp.ContentLength
	buf := make([]byte, 32*1024)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			wn, writeErr := dst.Write(buf[:n])
			written += int64(wn)
			if writeErr != nil {
				return written, fmt.Errorf("write %q: %w", book.Title, writeErr)
			}
			if onProgress != nil {
				onProgress(written, total)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return written, fmt.Errorf("read %q: %w", book.Title, readErr)
		}
	}
	return written, nil
}

func (c *Client) fetchFeed(ctx context.Context, feedURL string) (*atomFeed, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.fixScheme(feedURL), nil)
	if err != nil {
		return nil, fmt.Errorf("create OPDS request: %w", err)
	}
	req.Header.Set("Accept", "application/atom+xml, application/xml, text/xml;q=0.9, */*;q=0.8")
	c.applyAuth(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch OPDS feed %s: %w", feedURL, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read OPDS feed %s: %w", feedURL, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("OPDS feed %s returned HTTP %d: %s", feedURL, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var feed atomFeed
	if err := xml.Unmarshal(body, &feed); err != nil {
		return nil, fmt.Errorf("parse OPDS XML from %s: %w", feedURL, err)
	}
	return &feed, nil
}

func (c *Client) collectAcquisitionFeed(ctx context.Context, startURL string, firstFeed *atomFeed, addBook func(RemoteBook)) error {
	currURL := startURL
	currFeed := firstFeed
	visitedPages := map[string]struct{}{currURL: {}}

	for page := 0; page < maxFeedPages; page++ {
		for _, entry := range currFeed.Entries {
			if book, ok := c.entryToBook(currURL, entry); ok {
				addBook(book)
			}
		}

		nextHref, ok := findNextLink(currFeed.Links)
		if !ok {
			break
		}
		nextURL := c.resolveURL(currURL, nextHref)
		if _, seen := visitedPages[nextURL]; seen {
			break
		}
		visitedPages[nextURL] = struct{}{}

		nextFeed, err := c.fetchFeed(ctx, nextURL)
		if err != nil {
			return err
		}
		currURL = nextURL
		currFeed = nextFeed
	}
	return nil
}

func (c *Client) findMatchingShelfFeeds(
	ctx context.Context,
	currURL string,
	feed *atomFeed,
	shelfFilter map[string]struct{},
	visited map[string]struct{},
	depth int,
) ([]string, error) {
	if depth > maxNavDepth {
		return nil, nil
	}

	var matched []string
	var subNav []string

	for _, entry := range feed.Entries {
		href, isNav := entryNavigationLink(entry)
		if !isNav {
			continue
		}
		resolved := c.resolveURL(currURL, href)
		titleLower := strings.ToLower(strings.TrimSpace(entry.Title))

		if _, ok := shelfFilter[titleLower]; ok {
			matched = append(matched, resolved)
			continue
		}

		// Follow likely container navigation entries (Shelves, Magic Shelves, Libraries, etc.).
		if depth < maxNavDepth && isContainerNavEntry(titleLower, entry) {
			if _, seen := visited[resolved]; !seen {
				visited[resolved] = struct{}{}
				subNav = append(subNav, resolved)
			}
		}
	}

	for _, navURL := range subNav {
		subFeed, err := c.fetchFeed(ctx, navURL)
		if err != nil {
			return nil, err
		}
		if hasAcquisitionEntries(subFeed) {
			continue
		}
		subMatched, err := c.findMatchingShelfFeeds(ctx, navURL, subFeed, shelfFilter, visited, depth+1)
		if err != nil {
			return nil, err
		}
		matched = append(matched, subMatched...)
	}

	return matched, nil
}

func (c *Client) entryToBook(feedURL string, entry atomEntry) (RemoteBook, bool) {
	dlHref, format := c.pickAcquisitionLink(entry.Links)
	if dlHref == "" {
		return RemoteBook{}, false
	}

	id := strings.TrimSpace(entry.ID)
	if id == "" {
		id = dlHref
	}

	author := ""
	if len(entry.Authors) > 0 {
		author = strings.TrimSpace(entry.Authors[0].Name)
	}

	return RemoteBook{
		ID:          id,
		Title:       strings.TrimSpace(entry.Title),
		Author:      author,
		Format:      format,
		DownloadURL: c.resolveURL(feedURL, dlHref),
		Version:     strings.TrimSpace(entry.Updated),
	}, true
}

func (c *Client) pickAcquisitionLink(links []atomLink) (href string, format string) {
	var candidates []atomLink
	for _, l := range links {
		if l.Href != "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(l.Rel)), opdsAcquisitionRelPrefix) {
			candidates = append(candidates, l)
		}
	}
	if len(candidates) == 0 {
		return "", ""
	}

	if c.preferKepub {
		for _, l := range candidates {
			if isKepubLink(l) {
				return l.Href, "kepub"
			}
		}
	}
	for _, l := range candidates {
		if strings.Contains(strings.ToLower(l.Type), "epub") || strings.HasSuffix(strings.ToLower(l.Href), ".epub") {
			if isKepubLink(l) {
				return l.Href, "kepub"
			}
			return l.Href, "epub"
		}
	}
	first := candidates[0]
	return first.Href, normalizeFormat(first.Type, first.Href)
}

func isKepubLink(l atomLink) bool {
	lowerType := strings.ToLower(l.Type)
	lowerHref := strings.ToLower(l.Href)
	return strings.Contains(lowerType, "kepub") || strings.HasSuffix(lowerHref, ".kepub.epub")
}

func hasAcquisitionEntries(feed *atomFeed) bool {
	for _, e := range feed.Entries {
		for _, l := range e.Links {
			if l.Href != "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(l.Rel)), opdsAcquisitionRelPrefix) {
				return true
			}
		}
	}
	return false
}

func entryNavigationLink(entry atomEntry) (string, bool) {
	for _, l := range entry.Links {
		if l.Href == "" {
			continue
		}
		rel := strings.ToLower(strings.TrimSpace(l.Rel))
		typ := strings.ToLower(strings.TrimSpace(l.Type))
		if strings.HasPrefix(rel, opdsAcquisitionRelPrefix) {
			return "", false
		}
		if strings.Contains(typ, "application/atom+xml") || rel == "subsection" {
			return l.Href, true
		}
	}
	return "", false
}

func isContainerNavEntry(titleLower string, entry atomEntry) bool {
	for _, l := range entry.Links {
		if strings.Contains(strings.ToLower(l.Type), "kind=navigation") {
			return true
		}
	}
	return strings.Contains(titleLower, "shelf") ||
		strings.Contains(titleLower, "shelves") ||
		strings.Contains(titleLower, "librar") ||
		strings.Contains(titleLower, "collection")
}

func pickDefaultCatalogLink(baseURL string, feed *atomFeed) (string, bool) {
	var fallback string
	for _, e := range feed.Entries {
		href, ok := entryNavigationLink(e)
		if !ok {
			continue
		}
		resolved := resolveRawURL(baseURL, href)
		titleLower := strings.ToLower(strings.TrimSpace(e.Title))
		hrefLower := strings.ToLower(href)
		if strings.Contains(titleLower, "all books") || strings.Contains(titleLower, "catalog") || strings.Contains(hrefLower, "catalog") {
			return resolved, true
		}
		if fallback == "" {
			for _, l := range e.Links {
				if strings.Contains(strings.ToLower(l.Type), "kind=acquisition") {
					fallback = resolved
					break
				}
			}
		}
	}
	if fallback != "" {
		return fallback, true
	}
	return "", false
}

func findNextLink(links []atomLink) (string, bool) {
	for _, l := range links {
		if strings.EqualFold(strings.TrimSpace(l.Rel), "next") && strings.TrimSpace(l.Href) != "" {
			return strings.TrimSpace(l.Href), true
		}
	}
	return "", false
}

func (c *Client) applyAuth(req *http.Request) {
	if c.cfg.Username != "" {
		req.SetBasicAuth(c.cfg.Username, c.cfg.Password)
	}
}

func (c *Client) resolveURL(base, href string) string {
	return c.fixScheme(resolveRawURL(base, href))
}

func resolveRawURL(base, href string) string {
	b, err := url.Parse(base)
	if err != nil {
		return href
	}
	u, err := url.Parse(strings.TrimSpace(href))
	if err != nil {
		return href
	}
	return b.ResolveReference(u).String()
}

func (c *Client) fixScheme(raw string) string {
	base, err := url.Parse(c.cfg.OPDSURL)
	if err != nil {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	// Fix reverse-proxy setups where the OPDS server emits http:// links behind https://.
	if base.Scheme == "https" && u.Scheme == "http" && strings.EqualFold(u.Hostname(), base.Hostname()) {
		u.Scheme = "https"
	}
	return u.String()
}

func normalizeFormat(mimeType, href string) string {
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	lh := strings.ToLower(href)
	switch {
	case strings.Contains(mt, "kepub") || strings.HasSuffix(lh, ".kepub.epub"):
		return "kepub"
	case strings.Contains(mt, "epub") || strings.HasSuffix(lh, ".epub"):
		return "epub"
	case strings.Contains(mt, "pdf") || strings.HasSuffix(lh, ".pdf"):
		return "pdf"
	case strings.Contains(mt, "cbz") || strings.Contains(mt, "comicbook+zip") || strings.HasSuffix(lh, ".cbz"):
		return "cbz"
	case strings.Contains(mt, "cbr") || strings.Contains(mt, "comicbook-rar") || strings.HasSuffix(lh, ".cbr"):
		return "cbr"
	default:
		return "epub"
	}
}
