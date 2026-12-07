package grimmory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/VTWoods/GrimmoryKoboSync/internal/config"
)

type failingWriter struct{}

func (failingWriter) Write(p []byte) (int, error) {
	return 0, errors.New("disk full")
}

func TestFetchKoboSyncPaginationAndDownload(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/kobo/tok123/v1/library/sync":
			if r.Header.Get("x-kobo-synctoken") == "" {
				w.Header().Set("x-kobo-sync", "continue")
				w.Header().Set("x-kobo-synctoken", "page-2")
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{}, // empty item skipped
					{
						"NewEntitlement": map[string]any{
							"BookEntitlement": map[string]any{
								"Id":           "book-1",
								"Status":       "Active",
								"LastModified": "2026-01-01T00:00:00Z",
							},
							"BookMetadata": map[string]any{
								"Title":            "Dune",
								"ContributorRoles": []map[string]string{{"Name": "Frank Herbert"}},
								"DownloadUrls": []map[string]any{
									{"Format": "EPUB", "Url": srv.URL + "/dl/1.epub"},
									{"Format": "KEPUB", "Url": srv.URL + "/dl/1.kepub"},
								},
							},
						},
					},
					{
						"NewEntitlement": map[string]any{
							"BookEntitlement": map[string]any{"Id": ""},
							"BookMetadata":    map[string]any{"EntitlementId": "book-fallback", "RevisionId": "rev-1", "Title": "Fallback", "Contributors": []string{"Author Two"}, "DownloadUrls": []map[string]any{{"Format": "PDF", "Url": "/dl/fallback.pdf"}}},
						},
					},
					{
						"NewEntitlement": map[string]any{
							"BookEntitlement": map[string]any{"Id": ""},
							"BookMetadata":    map[string]any{"Title": "No ID"},
						},
					},
					{
						"NewEntitlement": map[string]any{
							"BookEntitlement": map[string]any{"Id": "no-url"},
							"BookMetadata":    map[string]any{"Title": "No URL"},
						},
					},
				})
				return
			}
			w.Header().Set("x-kobo-synctoken", "final-token")
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"ChangedEntitlement": map[string]any{
						"BookEntitlement": map[string]any{
							"Id":        "book-2",
							"IsRemoved": true,
						},
						"BookMetadata": map[string]any{
							"Title": "Removed Book",
						},
					},
				},
			})
		case "/dl/1.kepub":
			_, _ = w.Write([]byte("KEPUB-CONTENT"))
		case "/dl/error":
			http.Error(w, "boom", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(config.GrimmoryConfig{
		BaseURL:            srv.URL,
		Mode:               config.ModeKobo,
		KoboToken:          "tok123",
		InsecureSkipVerify: true,
		HTTPTimeoutSeconds: 10,
	}, true)

	res, err := client.FetchCatalog(context.Background(), "")
	if err != nil {
		t.Fatalf("FetchCatalog error: %v", err)
	}
	if res.NextSyncToken != "final-token" {
		t.Errorf("NextSyncToken = %q, want %q", res.NextSyncToken, "final-token")
	}
	if len(res.Books) != 3 {
		t.Fatalf("len(Books) = %d, want 3", len(res.Books))
	}
	if res.Books[0].Format != "kepub" {
		t.Errorf("Book[0].Format = %q, want kepub", res.Books[0].Format)
	}
	if res.Books[1].Author != "Author Two" || res.Books[1].Version != "rev-1" || res.Books[1].Format != "pdf" {
		t.Errorf("unexpected fallback book: %+v", res.Books[1])
	}
	if !res.Books[2].Removed {
		t.Errorf("Book[2].Removed = false, want true")
	}

	var buf bytes.Buffer
	var progressCalled bool
	n, err := client.Download(context.Background(), res.Books[0], &buf, func(written, total int64) {
		progressCalled = true
	})
	if err != nil {
		t.Fatalf("Download error: %v", err)
	}
	if !progressCalled || n != int64(len("KEPUB-CONTENT")) || buf.String() != "KEPUB-CONTENT" {
		t.Errorf("downloaded = %q (%d), progress=%v", buf.String(), n, progressCalled)
	}

	// Download error cases.
	if _, err := client.Download(context.Background(), RemoteBook{ID: "x"}, &buf, nil); err == nil {
		t.Fatal("expected error for empty download URL")
	}
	if _, err := client.Download(context.Background(), RemoteBook{Title: "Err", DownloadURL: srv.URL + "/dl/error"}, &buf, nil); err == nil {
		t.Fatal("expected HTTP 500 error")
	}
	if _, err := client.Download(context.Background(), res.Books[0], failingWriter{}, nil); err == nil {
		t.Fatal("expected write error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.Download(ctx, res.Books[0], &buf, nil); err == nil {
		t.Fatal("expected context canceled error")
	}
}

func TestFetchRESTModeWithLoginAndShelfFilter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/login":
			_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "jwt-xyz"})
		case "/api/v1/books":
			if r.Header.Get("Authorization") != "Bearer jwt-xyz" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content": []map[string]any{
					{
						"id":         42,
						"bookType":   "EPUB",
						"fileName":   "hail-mary.epub",
						"fileSizeKb": 1200,
						"metadata": map[string]any{
							"title":   "Project Hail Mary",
							"authors": []string{"Andy Weir"},
						},
						"shelves": []map[string]any{{"id": 1, "name": "Kobo"}},
					},
					{
						"id":       "str-id",
						"fileName": "fallback-book.cbz",
						"authors":  []string{"Comic Author"},
						"shelves":  []map[string]any{{"id": 1, "name": "Kobo"}},
					},
					{
						"id":       "title-only",
						"title":    "Top Level Title",
						"fileName": "top.cbr",
						"shelves":  []map[string]any{{"id": 1, "name": "Kobo"}},
					},
					{
						"id":       nil,
						"fileName": "null-id.epub",
						"shelves":  []map[string]any{{"id": 1, "name": "Kobo"}},
					},
					{
						"id":       99,
						"bookType": "PDF",
						"fileName": "manual.pdf",
						"metadata": map[string]any{
							"title":   "Manual",
							"authors": []string{"Someone"},
						},
						"shelves": []map[string]any{{"id": 2, "name": "Archive"}},
					},
				},
			})
		case "/api/v1/books/42/download":
			if r.Header.Get("Authorization") != "Bearer jwt-xyz" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte("BOOK42"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(config.GrimmoryConfig{
		BaseURL:            srv.URL,
		Mode:               config.ModeREST,
		Username:           "user",
		Password:           "pass",
		Shelves:            []string{"kobo"},
		HTTPTimeoutSeconds: 10,
	}, true)

	res, err := client.FetchCatalog(context.Background(), "")
	if err != nil {
		t.Fatalf("FetchCatalog error: %v", err)
	}
	if len(res.Books) != 3 {
		t.Fatalf("len(Books) = %d, want 3", len(res.Books))
	}
	if res.Books[0].ID != "42" || res.Books[0].Title != "Project Hail Mary" || res.Books[0].Author != "Andy Weir" {
		t.Errorf("unexpected book[0]: %+v", res.Books[0])
	}
	if res.Books[1].ID != "str-id" || res.Books[1].Title != "fallback-book" || res.Books[1].Format != "cbz" {
		t.Errorf("unexpected book[1]: %+v", res.Books[1])
	}
	if res.Books[2].Title != "Top Level Title" || res.Books[2].Format != "cbr" {
		t.Errorf("unexpected book[2]: %+v", res.Books[2])
	}

	var buf bytes.Buffer
	if _, err := client.Download(context.Background(), res.Books[0], &buf, nil); err != nil {
		t.Fatalf("REST Download error: %v", err)
	}
	if buf.String() != "BOOK42" {
		t.Errorf("got %q, want BOOK42", buf.String())
	}
}

func TestErrorPathsAndHelpers(t *testing.T) {
	// Unsupported mode.
	badMode := NewClient(config.GrimmoryConfig{BaseURL: "https://example.com", Mode: "weird", HTTPTimeoutSeconds: 5}, true)
	if _, err := badMode.FetchCatalog(context.Background(), ""); err == nil {
		t.Fatal("expected unsupported mode error")
	}

	// koboSyncEndpoint supports full URL without kobo_token as well as avoiding duplication.
	urlOnlyClient := NewClient(config.GrimmoryConfig{
		BaseURL: "https://books.example.com/api/kobo/tok123",
		Mode:    config.ModeKobo,
	}, true)
	if got := urlOnlyClient.koboSyncEndpoint(); got != "https://books.example.com/api/kobo/tok123/v1/library/sync" {
		t.Errorf("koboSyncEndpoint(url-only) = %q", got)
	}

	dupClient := NewClient(config.GrimmoryConfig{
		BaseURL:   "https://books.example.com/api/kobo/tok123",
		Mode:      config.ModeKobo,
		KoboToken: "tok123",
	}, true)
	if got := dupClient.koboSyncEndpoint(); got != "https://books.example.com/api/kobo/tok123/v1/library/sync" {
		t.Errorf("koboSyncEndpoint(full) = %q", got)
	}

	// normalizeDownloadURL: relative, https upgrade, unrelated host.
	c := NewClient(config.GrimmoryConfig{BaseURL: "https://books.example.com", HTTPTimeoutSeconds: 5}, false)
	if got := c.normalizeDownloadURL("/dl/1.epub"); got != "https://books.example.com/dl/1.epub" {
		t.Errorf("relative url = %q", got)
	}
	if got := c.normalizeDownloadURL("http://books.example.com/dl/1.epub"); got != "https://books.example.com/dl/1.epub" {
		t.Errorf("https upgrade = %q", got)
	}
	if got := c.normalizeDownloadURL("http://cdn.other.com/dl/1.epub"); got != "http://cdn.other.com/dl/1.epub" {
		t.Errorf("other host = %q", got)
	}

	// pickDownloadURL with preferKepub=false and empty list.
	if u, f := c.pickDownloadURL(nil); u != "" || f != "" {
		t.Errorf("empty pickDownloadURL = %q, %q", u, f)
	}
	if u, f := c.pickDownloadURL([]koboDownloadURL{
		{Format: "KEPUB", URL: "https://x/1.kepub"},
		{Format: "EPUB", URL: "https://x/1.epub"},
	}); u != "https://x/1.kepub" || f != "kepub" {
		t.Errorf("kepub-only match = %q, %q", u, f)
	}
	if u, f := c.pickDownloadURL([]koboDownloadURL{
		{Format: "EPUB", URL: "https://x/1.epub"},
	}); u != "https://x/1.epub" || f != "epub" {
		t.Errorf("epub match = %q, %q", u, f)
	}

	// normalizeFormat cases.
	for _, tc := range []struct {
		hint, name, want string
	}{
		{"KEPUB", "a", "kepub"},
		{"", "book.kepub.epub", "kepub"},
		{"EPUB", "a", "epub"},
		{"PDF", "a", "pdf"},
		{"CBZ", "a", "cbz"},
		{"CBR", "a", "cbr"},
		{"", "unknown.bin", "epub"},
	} {
		if got := normalizeFormat(tc.hint, tc.name); got != tc.want {
			t.Errorf("normalizeFormat(%q, %q) = %q, want %q", tc.hint, tc.name, got, tc.want)
		}
	}

	// REST error responses: login 401, empty token, books 500, empty books body, bad JSON.
	stage := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/login":
			switch stage {
			case 0:
				http.Error(w, "denied", http.StatusUnauthorized)
			case 1:
				_, _ = w.Write([]byte("not-json"))
			case 2:
				_, _ = w.Write([]byte(`{}`))
			default:
				_, _ = w.Write([]byte(`{"token":"ok"}`))
			}
		case "/api/v1/books":
			switch stage {
			case 3:
				http.Error(w, "err", http.StatusInternalServerError)
			case 4:
				w.WriteHeader(http.StatusOK) // empty body
			case 5:
				_, _ = w.Write([]byte(`[bad`))
			case 6:
				_, _ = w.Write([]byte(`{bad`))
			default:
				_, _ = w.Write([]byte(`[]`))
			}
		case "/api/kobo/bad/v1/library/sync":
			if stage == 7 {
				http.Error(w, "forbidden", http.StatusForbidden)
			} else {
				_, _ = w.Write([]byte(`not-json`))
			}
		}
	}))
	defer srv.Close()

	for _, s := range []int{0, 1, 2, 3, 5, 6} {
		stage = s
		rc := NewClient(config.GrimmoryConfig{BaseURL: srv.URL, Mode: config.ModeREST, Username: "u", Password: "p", HTTPTimeoutSeconds: 5}, true)
		if _, err := rc.FetchCatalog(context.Background(), ""); err == nil {
			t.Errorf("stage %d: expected error, got nil", s)
		}
	}

	// Empty books body succeeds with 0 books.
	stage = 4
	rc := NewClient(config.GrimmoryConfig{BaseURL: srv.URL, Mode: config.ModeREST, APIToken: "preset", HTTPTimeoutSeconds: 5}, true)
	if res, err := rc.FetchCatalog(context.Background(), ""); err != nil || len(res.Books) != 0 {
		t.Errorf("stage 4: got %+v, %v", res, err)
	}

	// Bare array response.
	stage = 99
	if res, err := rc.FetchCatalog(context.Background(), ""); err != nil || len(res.Books) != 0 {
		t.Errorf("bare array: got %+v, %v", res, err)
	}

	// Kobo HTTP error & bad JSON.
	for _, s := range []int{7, 8} {
		stage = s
		kc := NewClient(config.GrimmoryConfig{BaseURL: srv.URL, Mode: config.ModeKobo, KoboToken: "bad", HTTPTimeoutSeconds: 5}, true)
		if _, err := kc.FetchCatalog(context.Background(), ""); err == nil {
			t.Errorf("kobo stage %d: expected error", s)
		}
	}
}
