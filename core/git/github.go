package git

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	gitHubAPI = "https://api.github.com"
	gitHubWeb = "https://github.com"
	askFor    = 20 * time.Second // one request to GitHub
	pageSize  = 100
	// maxRepos are read of one installation.
	// shortcut: git does not get at the repos after these. Ask GitHub about the single repo
	// (GET /repos/OWNER/NAME/installation) when somebody has more.
	maxRepos = 3000
)

// permissions is what the app asks for: to push, also workflows, to work with pull requests
// and issues, and to read why a check failed. Nothing of the settings of a repo, so that
// what protects its main branch stays with the person.
var permissions = map[string]string{"metadata": "read", "contents": "write", "workflows": "write", "pull_requests": "write", "issues": "write",
	"actions": "read", "checks": "read", "statuses": "read"}

// gitHub talks to the REST API of GitHub.
type gitHub struct{ api, web string }

// refusal is an answer of GitHub that is not a success.
type refusal struct {
	Status  int
	Message string `json:"message"`
}

func (e *refusal) Error() string { return fmt.Sprintf("GitHub answered %d: %s", e.Status, e.Message) }

// refused returns the status with which GitHub refused, or 0.
func refused(err error) int {
	if r := (*refusal)(nil); errors.As(err, &r) {
		return r.Status
	}
	return 0
}

var client = &http.Client{Timeout: askFor, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (g gitHub) do(ctx context.Context, method, path, key string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, method, g.api+path, body)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	request.Header.Set("User-Agent", "Jentera")
	if key != "" {
		request.Header.Set("Authorization", "Bearer "+key)
	}
	answer, err := client.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = answer.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(answer.Body, 8<<20))
	if err != nil {
		return err
	}
	if answer.StatusCode/100 != 2 {
		r := &refusal{}
		_ = json.Unmarshal(raw, r) // the status says enough
		r.Status = answer.StatusCode
		return r
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// made is an app that a person just made on the page of GitHub.
type made struct {
	ID    int64  `json:"id"`
	Slug  string `json:"slug"`
	Name  string `json:"name"`
	PEM   string `json:"pem"`
	Owner struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"owner"`
}

// convert exchanges the code of a new app for the app and its key. It works once.
func (g gitHub) convert(ctx context.Context, code string) (*made, error) {
	app := &made{}
	if err := g.do(ctx, http.MethodPost, "/app-manifests/"+url.PathEscape(code)+"/conversions", "", nil, app); err != nil {
		return nil, err
	}
	if app.ID == 0 || app.Slug == "" || app.PEM == "" {
		return nil, errors.New("GitHub described no app")
	}
	return app, nil
}

// proof shows GitHub that a request comes from the app.
func proof(appID int64, key []byte) (string, error) {
	block, _ := pem.Decode(key)
	if block == nil {
		return "", errors.New("the key of the app is not PEM")
	}
	var private any
	private, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		if private, err = x509.ParsePKCS8PrivateKey(block.Bytes); err != nil {
			return "", err
		}
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: private}, nil)
	if err != nil {
		return "", err
	}
	now := time.Now() // the clocks may differ a little, and GitHub takes ten minutes at most
	return jwt.Signed(signer).Claims(jwt.Claims{Issuer: strconv.FormatInt(appID, 10), IssuedAt: jwt.NewNumericDate(now.Add(-time.Minute)),
		Expiry: jwt.NewNumericDate(now.Add(8 * time.Minute))}).Serialize()
}

// token is a key for the repos of one installation, or for one of them.
type token struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (g gitHub) token(ctx context.Context, proof string, installation int64, only map[string]any) (*token, error) {
	t := &token{}
	return t, g.do(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", installation), proof, only, t)
}

// installations asks where the app may work, and for which repos.
func (g gitHub) installations(ctx context.Context, proof string) ([]Installation, error) {
	var found []struct {
		ID      int64 `json:"id"`
		Account struct {
			Login string `json:"login"`
		} `json:"account"`
		Selection   string     `json:"repository_selection"`
		SuspendedAt *time.Time `json:"suspended_at"`
	}
	if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/app/installations?per_page=%d", pageSize), proof, nil, &found); err != nil {
		return nil, err
	}
	list := []Installation{}
	for _, f := range found {
		if f.SuspendedAt != nil {
			continue
		}
		i := Installation{ID: f.ID, Account: f.Account.Login, All: f.Selection == "all", Repos: []Repo{}}
		t, err := g.token(ctx, proof, f.ID, map[string]any{"permissions": map[string]string{"metadata": "read"}})
		if err != nil {
			return nil, err
		}
		for page := 1; len(i.Repos) < maxRepos; page++ {
			var answer struct {
				Repositories []struct {
					FullName string `json:"full_name"`
					Private  bool   `json:"private"`
				} `json:"repositories"`
			}
			if err := g.do(ctx, http.MethodGet, fmt.Sprintf("/installation/repositories?per_page=%d&page=%d", pageSize, page), t.Token, nil, &answer); err != nil {
				return nil, err
			}
			for _, r := range answer.Repositories {
				i.Repos = append(i.Repos, Repo{r.FullName, r.Private})
			}
			if len(answer.Repositories) < pageSize {
				break
			}
		}
		list = append(list, i)
	}
	return list, nil
}

func (g gitHub) uninstall(ctx context.Context, proof string, installation int64) error {
	return g.do(ctx, http.MethodDelete, fmt.Sprintf("/app/installations/%d", installation), proof, nil, nil)
}

// revoke ends a token before its time.
func (g gitHub) revoke(ctx context.Context, token string) error {
	return g.do(ctx, http.MethodDelete, "/installation/token", token, nil, nil)
}
