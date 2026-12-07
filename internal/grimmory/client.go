package grimmory

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/VTWoods/GrimmoryKoboSync/internal/config"
)

// RemoteBook represents a single book entry discovered on the Grimmory server.
type RemoteBook struct {
	ID          string
	Title       string
	Author      string
	FileName    string
	Format      string // e.g. "kepub", "epub", "pdf", "cbz"
	DownloadURL string
	Version     string
	Removed     bool
}

// CatalogResult holds the outcome of fetching books from Grimmory.
type CatalogResult struct {
	Books          []RemoteBook
	NextSyncToken  string
	IsFullSnapshot bool
}

// ProgressFunc reports bytes written and total expected bytes (-1 if unknown).
type ProgressFunc func(written, total int64)

// API abstracts Grimmory server operations for testing.
type API interface {
	FetchCatalog(ctx context.Context, syncToken string) (CatalogResult, error)
	Download(ctx context.Context, book RemoteBook, dst io.Writer, onProgress ProgressFunc) (int64, error)
}

// Client talks to a self-hosted Grimmory server over HTTP(S).
type Client struct {
	cfg        config.GrimmoryConfig
	preferKepub bool
	httpClient *http.Client
	authToken  string
}

// NewClient constructs a Grimmory HTTP client.
func NewClient(cfg config.GrimmoryConfig, preferKepub bool) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.InsecureSkipVerify {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // user opt-in for LAN self-signed certs
	}

	return &Client{
		cfg:         cfg,
		preferKepub: preferKepub,
		authToken:   cfg.APIToken,
		httpClient: &http.Client{
			Timeout:   cfg.HTTPTimeout(),
			Transport: transport,
		},
	}
}

// FetchCatalog retrieves books from Grimmory using the configured mode ("kobo" or "rest").
func (c *Client) FetchCatalog(ctx context.Context, syncToken string) (CatalogResult, error) {
	switch c.cfg.Mode {
	case config.ModeKobo:
		return c.fetchKoboSync(ctx, syncToken)
	case config.ModeREST:
		return c.fetchRESTCatalog(ctx)
	default:
		return CatalogResult{}, fmt.Errorf("unsupported grimmory mode %q", c.cfg.Mode)
	}
}

// Download streams a book from Grimmory into dst, reporting byte progress.
func (c *Client) Download(ctx context.Context, book RemoteBook, dst io.Writer, onProgress ProgressFunc) (int64, error) {
	if book.DownloadURL == "" {
		return 0, fmt.Errorf("book %q (%s) has empty download URL", book.Title, book.ID)
	}

	dlURL := c.normalizeDownloadURL(book.DownloadURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return 0, fmt.Errorf("create download request: %w", err)
	}
	if c.cfg.Mode == config.ModeREST && c.authToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.authToken)
	}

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

func (c *Client) normalizeDownloadURL(raw string) string {
	base, err := url.Parse(c.cfg.BaseURL)
	if err != nil {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if !u.IsAbs() {
		return base.ResolveReference(u).String()
	}
	// Fix common reverse-proxy misconfiguration where server emits http:// links behind https://.
	if base.Scheme == "https" && u.Scheme == "http" && strings.EqualFold(u.Hostname(), base.Hostname()) {
		u.Scheme = "https"
	}
	return u.String()
}

// --- Kobo Sync Mode (/api/kobo/{token}/v1/library/sync) ---

type koboSyncItem struct {
	NewEntitlement     *koboEntitlementEnvelope `json:"NewEntitlement"`
	ChangedEntitlement *koboEntitlementEnvelope `json:"ChangedEntitlement"`
}

type koboEntitlementEnvelope struct {
	BookEntitlement koboBookEntitlement `json:"BookEntitlement"`
	BookMetadata    koboBookMetadata    `json:"BookMetadata"`
}

type koboBookEntitlement struct {
	ID           string `json:"Id"`
	Status       string `json:"Status"`
	IsRemoved    bool   `json:"IsRemoved"`
	LastModified string `json:"LastModified"`
}

type koboBookMetadata struct {
	EntitlementID    string            `json:"EntitlementId"`
	RevisionID       string            `json:"RevisionId"`
	Title            string            `json:"Title"`
	ContributorRoles []koboContributor `json:"ContributorRoles"`
	Contributors     []string          `json:"Contributors"`
	DownloadUrls     []koboDownloadURL `json:"DownloadUrls"`
}

type koboContributor struct {
	Name string `json:"Name"`
}

type koboDownloadURL struct {
	Format string `json:"Format"`
	URL    string `json:"Url"`
	Size   int64  `json:"Size"`
}

func (c *Client) koboSyncEndpoint() string {
	if c.cfg.KoboToken == "" {
		return c.cfg.BaseURL + "/v1/library/sync"
	}
	suffix := "/api/kobo/" + url.PathEscape(c.cfg.KoboToken)
	if strings.HasSuffix(c.cfg.BaseURL, suffix) {
		return c.cfg.BaseURL + "/v1/library/sync"
	}
	return c.cfg.BaseURL + suffix + "/v1/library/sync"
}

func (c *Client) fetchKoboSync(ctx context.Context, initialToken string) (CatalogResult, error) {
	endpoint := c.koboSyncEndpoint()
	token := initialToken

	byID := make(map[string]RemoteBook)
	order := make([]string, 0)

	const maxPages = 50
	for page := 0; page < maxPages; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return CatalogResult{}, fmt.Errorf("create kobo sync request: %w", err)
		}
		if token != "" {
			req.Header.Set("x-kobo-synctoken", token)
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return CatalogResult{}, fmt.Errorf("kobo sync request: %w", err)
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return CatalogResult{}, fmt.Errorf("read kobo sync response: %w", readErr)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return CatalogResult{}, fmt.Errorf("kobo sync failed with HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}

		var items []koboSyncItem
		if err := json.Unmarshal(body, &items); err != nil {
			return CatalogResult{}, fmt.Errorf("decode kobo sync response: %w", err)
		}

		for _, item := range items {
			env := item.NewEntitlement
			if env == nil {
				env = item.ChangedEntitlement
			}
			if env == nil {
				continue
			}

			book, ok := c.convertKoboEntitlement(env)
			if !ok {
				continue
			}
			if _, exists := byID[book.ID]; !exists {
				order = append(order, book.ID)
			}
			byID[book.ID] = book
		}

		if next := strings.TrimSpace(resp.Header.Get("x-kobo-synctoken")); next != "" {
			token = next
		}
		if !strings.EqualFold(strings.TrimSpace(resp.Header.Get("x-kobo-sync")), "continue") {
			break
		}
	}

	books := make([]RemoteBook, 0, len(order))
	for _, id := range order {
		books = append(books, byID[id])
	}

	return CatalogResult{
		Books:          books,
		NextSyncToken:  token,
		IsFullSnapshot: initialToken == "",
	}, nil
}

func (c *Client) convertKoboEntitlement(env *koboEntitlementEnvelope) (RemoteBook, bool) {
	id := strings.TrimSpace(env.BookEntitlement.ID)
	if id == "" {
		id = strings.TrimSpace(env.BookMetadata.EntitlementID)
	}
	if id == "" {
		return RemoteBook{}, false
	}

	removed := env.BookEntitlement.IsRemoved || strings.EqualFold(env.BookEntitlement.Status, "Archived")

	author := ""
	if len(env.BookMetadata.ContributorRoles) > 0 {
		author = strings.TrimSpace(env.BookMetadata.ContributorRoles[0].Name)
	} else if len(env.BookMetadata.Contributors) > 0 {
		author = strings.TrimSpace(env.BookMetadata.Contributors[0])
	}

	dlURL, format := c.pickDownloadURL(env.BookMetadata.DownloadUrls)
	if !removed && dlURL == "" {
		return RemoteBook{}, false
	}

	version := strings.TrimSpace(env.BookEntitlement.LastModified)
	if version == "" {
		version = strings.TrimSpace(env.BookMetadata.RevisionID)
	}

	return RemoteBook{
		ID:          id,
		Title:       strings.TrimSpace(env.BookMetadata.Title),
		Author:      author,
		Format:      format,
		DownloadURL: dlURL,
		Version:     version,
		Removed:     removed,
	}, true
}

func (c *Client) pickDownloadURL(urls []koboDownloadURL) (string, string) {
	if len(urls) == 0 {
		return "", ""
	}
	if c.preferKepub {
		for _, u := range urls {
			f := strings.ToUpper(strings.TrimSpace(u.Format))
			if (strings.Contains(f, "KEPUB") || f == "EPUB3") && u.URL != "" {
				return u.URL, "kepub"
			}
		}
	}
	for _, u := range urls {
		f := strings.ToUpper(strings.TrimSpace(u.Format))
		if strings.Contains(f, "EPUB") && u.URL != "" {
			if strings.Contains(f, "KEPUB") {
				return u.URL, "kepub"
			}
			return u.URL, "epub"
		}
	}
	first := urls[0]
	return first.URL, normalizeFormat(first.Format, first.URL)
}

// --- REST API Mode (/api/v1/) ---

type restLoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type restLoginResponse struct {
	Token       string `json:"token"`
	AccessToken string `json:"accessToken"`
}

type restShelf struct {
	ID   json.RawMessage `json:"id"`
	Name string          `json:"name"`
}

type restBook struct {
	ID       json.RawMessage `json:"id"`
	BookType string          `json:"bookType"`
	FileName string          `json:"fileName"`
	FileSize int64           `json:"fileSizeKb"`
	AddedOn  string          `json:"addedOn"`
	Metadata struct {
		Title   string   `json:"title"`
		Authors []string `json:"authors"`
	} `json:"metadata"`
	Title   string   `json:"title"`
	Authors []string `json:"authors"`
	Shelves []struct {
		ID   json.RawMessage `json:"id"`
		Name string          `json:"name"`
	} `json:"shelves"`
}

func (c *Client) fetchRESTCatalog(ctx context.Context) (CatalogResult, error) {
	if err := c.ensureRESTAuth(ctx); err != nil {
		return CatalogResult{}, err
	}

	rawBooks, err := c.getRESTBooks(ctx, c.cfg.BaseURL+"/api/v1/books")
	if err != nil {
		return CatalogResult{}, err
	}

	shelfFilter := make(map[string]struct{}, len(c.cfg.Shelves))
	for _, s := range c.cfg.Shelves {
		if trimmed := strings.ToLower(strings.TrimSpace(s)); trimmed != "" {
			shelfFilter[trimmed] = struct{}{}
		}
	}

	var books []RemoteBook
	for _, rb := range rawBooks {
		if len(shelfFilter) > 0 && !bookMatchesShelves(rb, shelfFilter) {
			continue
		}
		id := rawIDToString(rb.ID)
		if id == "" {
			continue
		}

		title := strings.TrimSpace(rb.Metadata.Title)
		if title == "" {
			title = strings.TrimSpace(rb.Title)
		}
		if title == "" {
			title = strings.TrimSuffix(rb.FileName, path.Ext(rb.FileName))
		}

		author := ""
		if len(rb.Metadata.Authors) > 0 {
			author = strings.TrimSpace(rb.Metadata.Authors[0])
		} else if len(rb.Authors) > 0 {
			author = strings.TrimSpace(rb.Authors[0])
		}

		format := normalizeFormat(rb.BookType, rb.FileName)
		version := fmt.Sprintf("%s:%d", rb.AddedOn, rb.FileSize)

		books = append(books, RemoteBook{
			ID:          id,
			Title:       title,
			Author:      author,
			FileName:    rb.FileName,
			Format:      format,
			DownloadURL: fmt.Sprintf("%s/api/v1/books/%s/download", c.cfg.BaseURL, url.PathEscape(id)),
			Version:     version,
		})
	}

	return CatalogResult{
		Books:          books,
		IsFullSnapshot: true,
	}, nil
}

func (c *Client) ensureRESTAuth(ctx context.Context) error {
	if c.authToken != "" {
		return nil
	}
	payload, err := json.Marshal(restLoginRequest{
		Username: c.cfg.Username,
		Password: c.cfg.Password,
	})
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/api/v1/auth/login", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("create login request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("login to Grimmory: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read login response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Grimmory login failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var lr restLoginResponse
	if err := json.Unmarshal(body, &lr); err != nil {
		return fmt.Errorf("decode login response: %w", err)
	}
	token := strings.TrimSpace(lr.Token)
	if token == "" {
		token = strings.TrimSpace(lr.AccessToken)
	}
	if token == "" {
		return fmt.Errorf("Grimmory login response did not contain a bearer token")
	}
	c.authToken = token
	return nil
}

func (c *Client) getRESTBooks(ctx context.Context, endpoint string) ([]restBook, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create books request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.authToken)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch books: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read books response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("fetch books failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []restBook
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, fmt.Errorf("decode books array: %w", err)
		}
		return list, nil
	}

	var page struct {
		Content []restBook `json:"content"`
	}
	if err := json.Unmarshal(trimmed, &page); err != nil {
		return nil, fmt.Errorf("decode paged books: %w", err)
	}
	return page.Content, nil
}

func bookMatchesShelves(b restBook, filter map[string]struct{}) bool {
	for _, s := range b.Shelves {
		if _, ok := filter[strings.ToLower(strings.TrimSpace(s.Name))]; ok {
			return true
		}
	}
	return false
}

func rawIDToString(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	if unq, err := strconv.Unquote(s); err == nil {
		return strings.TrimSpace(unq)
	}
	return s
}

func normalizeFormat(formatHint, fileOrURL string) string {
	hint := strings.ToLower(strings.TrimSpace(formatHint))
	lowerName := strings.ToLower(fileOrURL)
	switch {
	case strings.Contains(hint, "kepub") || strings.HasSuffix(lowerName, ".kepub.epub"):
		return "kepub"
	case strings.Contains(hint, "epub") || strings.HasSuffix(lowerName, ".epub"):
		return "epub"
	case strings.Contains(hint, "pdf") || strings.HasSuffix(lowerName, ".pdf"):
		return "pdf"
	case strings.Contains(hint, "cbz") || strings.HasSuffix(lowerName, ".cbz"):
		return "cbz"
	case strings.Contains(hint, "cbr") || strings.HasSuffix(lowerName, ".cbr"):
		return "cbr"
	default:
		return "epub"
	}
}
