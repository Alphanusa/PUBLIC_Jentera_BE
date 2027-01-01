// Package git logs git in on every server and computer of a person, after the person
// connected GitHub once. Jentera makes a GitHub App of the person's own for that, keeps its
// key, and hands out tokens that are for one repo and end within an hour. Git asks for one
// through the SSH connection of its server (core/server/git.go) each time it needs one, so
// nothing is stored there.
//
// GitHub is the only provider so far. What is stored and what the API shows names the
// provider, so that another one can come next to it.
package git

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
)

// GitHub is the provider of a Record.
const GitHub = "github"

// Record is an app at a provider that a person made from Jentera. The gorm tags are only
// for storage that uses GORM.
type Record struct {
	ID            uuid.UUID
	Provider      string
	OwnerID       uuid.UUID
	OwnerName     string
	Name          string
	AppID         int64
	Slug          string
	Account       string         // that owns the app there
	Organization  bool           // the account is one
	Secret        []byte         // the private key, encrypted
	Installations []Installation `gorm:"serializer:json"`
	Problem       *string
	CheckedAt     *time.Time
	CreatedAt     time.Time
}

// Installation is an account whose owner let the app in.
type Installation struct {
	ID      int64  `json:"id"`
	Account string `json:"account"`
	All     bool   `json:"all"` // also the repos that come later
	Repos   []Repo `json:"repos"`
}

// Repo is a repo that the app may use.
type Repo struct {
	Name    string `json:"name"` // OWNER/NAME
	Private bool   `json:"private"`
}

// Repository is the storage this package needs. What is not there is core.ErrNotFound, and
// an app that is there already core.ErrDuplicate.
type Repository interface {
	Create(ctx context.Context, a *Record) error
	Find(ctx context.Context, id uuid.UUID) (*Record, error)
	// List returns those of owner, or of everyone when it is nil, the oldest first.
	List(ctx context.Context, owner *uuid.UUID) ([]Record, error)
	Update(ctx context.Context, a *Record, columns ...string) error
	Delete(ctx context.Context, id uuid.UUID) error
}

// installation returns the one that opens a repo, or nil.
func (a *Record) installation(repo string) *Installation {
	for i := range a.Installations {
		if slices.ContainsFunc(a.Installations[i].Repos, func(r Repo) bool { return strings.EqualFold(r.Name, repo) }) {
			return &a.Installations[i]
		}
	}
	return nil
}

const (
	StatusReady        = "ready"
	StatusNotInstalled = "not_installed" // the person has not chosen its repos yet
	StatusFailed       = "failed"
)

// App is an app as the API shows it.
type App struct {
	ID           uuid.UUID `json:"id"`
	Provider     string    `json:"provider"`
	Name         string    `json:"name"`
	Account      string    `json:"account"`
	Organization bool      `json:"organization"`
	Owner        core.Ref  `json:"owner"`
	Status       string    `json:"status"`
	Problem      *string   `json:"problem"`
	AllRepos     bool      `json:"all_repos"` // also the ones that come later
	Repos        []Repo    `json:"repos"`
	// InstallURL is where the person chooses the repos, and SettingsURL where the app is.
	InstallURL  string     `json:"install_url"`
	SettingsURL string     `json:"settings_url"`
	CheckedAt   *time.Time `json:"checked_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

func (s *Service) view(a *Record) *App {
	v := &App{ID: a.ID, Provider: a.Provider, Name: a.Name, Account: a.Account, Organization: a.Organization, Owner: core.Ref{ID: a.OwnerID, Name: a.OwnerName},
		Status: StatusReady, Problem: a.Problem, Repos: []Repo{}, InstallURL: s.hub.web + "/apps/" + a.Slug + "/installations/new",
		SettingsURL: s.hub.web + "/settings/apps/" + a.Slug, CheckedAt: a.CheckedAt, CreatedAt: a.CreatedAt}
	if a.Organization {
		v.SettingsURL = s.hub.web + "/organizations/" + a.Account + "/settings/apps/" + a.Slug
	}
	switch {
	case a.Problem != nil:
		v.Status = StatusFailed
	case len(a.Installations) == 0:
		v.Status = StatusNotInstalled
	}
	for _, i := range a.Installations {
		v.AllRepos = v.AllRepos || i.All
		v.Repos = append(v.Repos, i.Repos...)
	}
	slices.SortFunc(v.Repos, func(a, b Repo) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return v
}
