package directory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var ErrExternalUser = errors.New("external SSO users are managed by their identity provider")
var ErrNotFound = errors.New("directory user not found")
var ErrConflict = errors.New("directory user already exists")

type User struct {
	Username string `json:"login"`
	Email    string `json:"email"`
	SourceID int64  `json:"source_id"`
	ID       int64  `json:"id"`
}

type CreateUser struct {
	Username string `json:"username"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

type Directory interface {
	List(context.Context) ([]User, error)
	Find(context.Context, string) (User, error)
	Create(context.Context, CreateUser) (User, error)
	Delete(context.Context, string) error
	SetAvatar(context.Context, string, []byte) error
	AuthSourcesURL() string
}

type Gitea struct {
	base, public, token string
	client              *http.Client
}

// NewGitea targets the in-cluster Service origin for API calls; public is the
// origin users reach from a browser and only feeds AuthSourcesURL.
func NewGitea(base, public, token string) *Gitea {
	return &Gitea{base: strings.TrimRight(base, "/"), public: strings.TrimRight(public, "/"), token: token, client: &http.Client{
		Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (g *Gitea) AuthSourcesURL() string {
	base := g.base
	if g.public != "" {
		base = g.public
	}
	return base + "/admin/auths"
}

func (g *Gitea) request(ctx context.Context, method, endpoint string, in, out any, sudo ...string) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	r, err := http.NewRequestWithContext(ctx, method, g.base+"/api/v1"+endpoint, body)
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "token "+g.token)
	if len(sudo) > 0 {
		r.Header.Set("Sudo", sudo[0])
	}
	if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusConflict, http.StatusUnprocessableEntity:
		if method == http.MethodPost {
			return ErrConflict
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Gitea directory returned HTTP %d", resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}

func (g *Gitea) SetAvatar(ctx context.Context, username string, png []byte) error {
	return g.request(ctx, http.MethodPost, "/user/avatar", struct {
		Image []byte `json:"image"`
	}{Image: png}, nil, username)
}

func (g *Gitea) List(ctx context.Context) ([]User, error) {
	users := []User{}
	for page := 1; ; page++ {
		var batch []User
		if err := g.request(ctx, http.MethodGet, fmt.Sprintf("/admin/users?page=%d&limit=50", page), nil, &batch); err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			return users, nil
		}
		users = append(users, batch...)
	}
}

func (g *Gitea) Find(ctx context.Context, name string) (User, error) {
	// The administrator listing exposes the identity source.
	users, err := g.List(ctx)
	if err != nil {
		return User{}, err
	}
	for _, u := range users {
		if strings.EqualFold(u.Username, name) {
			return u, nil
		}
	}
	return User{}, ErrNotFound
}

func (g *Gitea) Create(ctx context.Context, in CreateUser) (User, error) {
	var user User
	err := g.request(ctx, http.MethodPost, "/admin/users", in, &user)
	return user, err
}

func (g *Gitea) Delete(ctx context.Context, name string) error {
	user, err := g.Find(ctx, name)
	if err != nil {
		return err
	}
	if user.SourceID != 0 {
		return ErrExternalUser
	}
	return g.request(ctx, http.MethodDelete, "/admin/users/"+url.PathEscape(user.Username), nil, nil)
}
