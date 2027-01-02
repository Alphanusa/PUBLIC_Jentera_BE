package connection

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
)

// Reference is a link to a document or a repository of a project. Only a user writes them:
// every agent of the project gets all of them, and an AI can be led astray by what it reads.
type Reference struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// All references of a project are in the context of each of its agents, and on the command
// line that starts it, so they have to stay few and short.
const (
	maxReferences    = 20
	maxReferenceName = 100 // characters
	maxReferenceURL  = 500 // bytes
)

// cleanReferences checks the references and brings them into the form that is stored.
func cleanReferences(list []Reference) ([]Reference, error) {
	bad := func(message string) error { return core.NewError(http.StatusBadRequest, "validation_error", message) }
	if len(list) > maxReferences {
		return nil, bad("Satu project paling banyak punya 20 referensi")
	}
	done := make([]Reference, len(list))
	for i, r := range list {
		r.Name, r.URL = strings.Join(strings.Fields(r.Name), " "), strings.TrimSpace(r.URL)
		if r.Name == "" || utf8.RuneCountInString(r.Name) > maxReferenceName || strings.ContainsFunc(r.Name, unicode.IsControl) {
			return nil, bad("Nama referensi wajib diisi, paling panjang 100 karakter")
		}
		link, err := url.Parse(r.URL)
		if err != nil || link.Scheme != "https" && link.Scheme != "http" || link.Host == "" || len(r.URL) > maxReferenceURL || strings.ContainsFunc(r.URL, unicode.IsSpace) {
			return nil, bad("Tautan referensi harus diawali https:// atau http://, tanpa spasi, paling panjang 500 karakter")
		}
		if link.User != nil {
			return nil, bad("Tautan referensi tidak boleh berisi username, password, atau token")
		}
		done[i] = r
	}
	return done, nil
}

// References returns those of the project of a chat.
func (s *Service) References(ctx context.Context, chatID uuid.UUID) ([]Reference, error) {
	chat, err := s.repo.FindChat(ctx, chatID)
	if err != nil {
		return nil, err
	}
	return chat.References, nil
}
