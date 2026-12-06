package sync

import (
	"path/filepath"
	"strings"
	"unicode"

	"github.com/VTWoods/GrimmoryKoboSync/internal/grimmory"
)

const maxComponentRunes = 96

// SanitizePathComponent produces a FAT32-safe filename or directory component.
func SanitizePathComponent(s string) string {
	var b strings.Builder
	b.Grow(len(s))

	lastSpace := false
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		switch r {
		case '\\', '/', ':', '*', '?', '"', '<', '>', '|':
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}

	cleaned := strings.Trim(b.String(), " .")
	if cleaned == "" {
		return "Unknown"
	}

	runes := []rune(cleaned)
	if len(runes) > maxComponentRunes {
		cleaned = strings.TrimRight(string(runes[:maxComponentRunes]), " .")
	}
	if cleaned == "" {
		return "Unknown"
	}
	return cleaned
}

// BookDestination computes the full local file path for a synced book.
func BookDestination(baseDir string, subdirByAuthor bool, book grimmory.RemoteBook) string {
	title := SanitizePathComponent(book.Title)
	ext := extensionForFormat(book.Format)
	fileName := title + ext

	if subdirByAuthor {
		author := SanitizePathComponent(book.Author)
		return filepath.Join(baseDir, author, fileName)
	}
	return filepath.Join(baseDir, fileName)
}

func extensionForFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "kepub":
		return ".kepub.epub"
	case "epub":
		return ".epub"
	case "pdf":
		return ".pdf"
	case "cbz":
		return ".cbz"
	case "cbr":
		return ".cbr"
	default:
		return ".epub"
	}
}
