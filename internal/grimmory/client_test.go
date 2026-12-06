package grimmory

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/VTWoods/GrimmoryKoboSync/internal/config"
)

func TestOPDSDirectFeedPaginationBasicAuthAndDownload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "reader" || pass != "secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		switch r.URL.RequestURI() {
		case "/api/v1/opds/catalog":
			w.Header().Set("Content-Type", "application/atom+xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <id>urn:grimmory:catalog</id>
  <title>All Books</title>
  <link rel="next" href="/api/v1/opds/catalog?page=2" type="application/atom+xml;profile=opds-catalog;kind=acquisition"/>
  <entry>
    <id>urn:grimmory:book:1</id>
    <title>Dune</title>
    <updated>2026-01-01T00:00:00Z</updated>
    <author><name>Frank Herbert</name></author>
    <link rel="http://opds-spec.org/acquisition" href="/api/v1/opds/1/download.epub" type="application/epub+zip"/>
    <link rel="http://opds-spec.org/acquisition" href="/api/v1/opds/1/download.kepub.epub" type="application/epub+zip"/>
  </entry>
</feed>`))
		case "/api/v1/opds/catalog?page=2":
			w.Header().Set("Content-Type", "application/atom+xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <id>urn:grimmory:catalog:2</id>
  <title>All Books</title>
  <entry>
    <id>urn:grimmory:book:2</id>
    <title>Project Hail Mary</title>
    <updated>2026-02-01T00:00:00Z</updated>
    <author><name>Andy Weir</name></author>
    <link rel="http://opds-spec.org/acquisition" href="/api/v1/opds/2/download" type="application/epub+zip"/>
  </entry>
</feed>`))
		case "/api/v1/opds/1/download.kepub.epub":
			_, _ = w.Write([]byte("DUNE-KEPUB"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(config.GrimmoryConfig{
		OPDSURL:            srv.URL + "/api/v1/opds/catalog",
		Username:           "reader",
		Password:           "secret",
		HTTPTimeoutSeconds: 10,
	}, true)

	res, err := client.FetchCatalog(context.Background())
	if err != nil {
		t.Fatalf("FetchCatalog error: %v", err)
	}
	if len(res.Books) != 2 {
		t.Fatalf("len(Books) = %d, want 2", len(res.Books))
	}
	if res.Books[0].Format != "kepub" || res.Books[0].Author != "Frank Herbert" {
		t.Errorf("unexpected book[0]: %+v", res.Books[0])
	}
	if res.Books[1].Format != "epub" || res.Books[1].Title != "Project Hail Mary" {
		t.Errorf("unexpected book[1]: %+v", res.Books[1])
	}

	var buf bytes.Buffer
	n, err := client.Download(context.Background(), res.Books[0], &buf, nil)
	if err != nil {
		t.Fatalf("Download error: %v", err)
	}
	if n != int64(len("DUNE-KEPUB")) || buf.String() != "DUNE-KEPUB" {
		t.Errorf("downloaded = %q (%d), want DUNE-KEPUB", buf.String(), n)
	}
}

func TestOPDSNavigationShelfFilter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml")
		switch r.URL.RequestURI() {
		case "/api/v1/opds":
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <id>urn:grimmory:root</id>
  <title>Grimmory OPDS</title>
  <entry>
    <id>urn:grimmory:all</id>
    <title>All Books</title>
    <link rel="subsection" href="/api/v1/opds/catalog" type="application/atom+xml;profile=opds-catalog;kind=acquisition"/>
  </entry>
  <entry>
    <id>urn:grimmory:shelves</id>
    <title>Shelves</title>
    <link rel="subsection" href="/api/v1/opds/shelves" type="application/atom+xml;profile=opds-catalog;kind=navigation"/>
  </entry>
</feed>`))
		case "/api/v1/opds/shelves":
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <id>urn:grimmory:shelves</id>
  <title>Shelves</title>
  <entry>
    <id>urn:grimmory:shelf:kobo</id>
    <title>Kobo</title>
    <link rel="subsection" href="/api/v1/opds/catalog?shelfId=7" type="application/atom+xml;profile=opds-catalog;kind=acquisition"/>
  </entry>
  <entry>
    <id>urn:grimmory:shelf:archive</id>
    <title>Archive</title>
    <link rel="subsection" href="/api/v1/opds/catalog?shelfId=8" type="application/atom+xml;profile=opds-catalog;kind=acquisition"/>
  </entry>
</feed>`))
		case "/api/v1/opds/catalog?shelfId=7":
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <id>urn:grimmory:shelf:7</id>
  <title>Kobo</title>
  <entry>
    <id>urn:grimmory:book:42</id>
    <title>The Hobbit</title>
    <updated>2026-03-01T00:00:00Z</updated>
    <author><name>J.R.R. Tolkien</name></author>
    <link rel="http://opds-spec.org/acquisition" href="/api/v1/opds/42/download" type="application/epub+zip"/>
  </entry>
</feed>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(config.GrimmoryConfig{
		OPDSURL:            srv.URL + "/api/v1/opds",
		Shelves:            []string{"kobo"},
		HTTPTimeoutSeconds: 10,
	}, true)

	res, err := client.FetchCatalog(context.Background())
	if err != nil {
		t.Fatalf("FetchCatalog error: %v", err)
	}
	if len(res.Books) != 1 || res.Books[0].Title != "The Hobbit" {
		t.Fatalf("unexpected shelf books: %+v", res.Books)
	}
}
