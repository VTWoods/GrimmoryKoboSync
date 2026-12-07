package grimmory

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/VTWoods/GrimmoryKoboSync/internal/config"
)

func TestFetchKoboSyncPaginationAndDownload(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/kobo/tok123/v1/library/sync":
			if r.Header.Get("x-kobo-synctoken") == "" {
				w.Header().Set("x-kobo-sync", "continue")
				w.Header().Set("x-kobo-synctoken", "page-2")
				_ = json.NewEncoder(w).Encode([]map[string]any{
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
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(config.GrimmoryConfig{
		BaseURL:            srv.URL,
		Mode:               config.ModeKobo,
		KoboToken:          "tok123",
		HTTPTimeoutSeconds: 10,
	}, true)

	res, err := client.FetchCatalog(context.Background(), "")
	if err != nil {
		t.Fatalf("FetchCatalog error: %v", err)
	}
	if res.NextSyncToken != "final-token" {
		t.Errorf("NextSyncToken = %q, want %q", res.NextSyncToken, "final-token")
	}
	if len(res.Books) != 2 {
		t.Fatalf("len(Books) = %d, want 2", len(res.Books))
	}
	if res.Books[0].Format != "kepub" {
		t.Errorf("Book[0].Format = %q, want kepub", res.Books[0].Format)
	}
	if !res.Books[1].Removed {
		t.Errorf("Book[1].Removed = false, want true")
	}

	var buf bytes.Buffer
	n, err := client.Download(context.Background(), res.Books[0], &buf, nil)
	if err != nil {
		t.Fatalf("Download error: %v", err)
	}
	if n != int64(len("KEPUB-CONTENT")) || buf.String() != "KEPUB-CONTENT" {
		t.Errorf("downloaded = %q (%d), want KEPUB-CONTENT", buf.String(), n)
	}
}

func TestFetchRESTModeWithLoginAndShelfFilter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/login":
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "jwt-xyz"})
		case "/api/v1/books":
			if r.Header.Get("Authorization") != "Bearer jwt-xyz" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":       42,
					"bookType": "EPUB",
					"fileName": "hail-mary.epub",
					"fileSizeKb": 1200,
					"metadata": map[string]any{
						"title":   "Project Hail Mary",
						"authors": []string{"Andy Weir"},
					},
					"shelves": []map[string]any{{"id": 1, "name": "Kobo"}},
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
			})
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
	if len(res.Books) != 1 {
		t.Fatalf("len(Books) = %d, want 1", len(res.Books))
	}
	if res.Books[0].ID != "42" || res.Books[0].Title != "Project Hail Mary" || res.Books[0].Author != "Andy Weir" {
		t.Errorf("unexpected book: %+v", res.Books[0])
	}
}
