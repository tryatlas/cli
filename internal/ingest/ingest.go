// Package ingest talks to the ingest host: cloud Projects ("workspaces" in the
// server's vocabulary) now, the capture drain later (SPEC §4.4, §6.7).
package ingest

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

	"github.com/tryatlas/cli/internal/hosts"
)

const timeout = 30 * time.Second

// Tokens supplies access JWTs. Invalidate is called once after a 401.
type Tokens interface {
	Token(ctx context.Context) (string, error)
	Invalidate()
}

// Client calls the ingest host with a bearer JWT.
type Client struct {
	Base   string
	Tokens Tokens
	HTTP   *http.Client
}

// New returns a client with a 30 s timeout.
func New(base string, tokens Tokens) *Client {
	return &Client{Base: base, Tokens: tokens, HTTP: &http.Client{Timeout: timeout, CheckRedirect: hosts.SameOrigin}}
}

// Error is a non-2xx answer. Body codes come from {"error":{"code","message"}}.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("Atlas said %d %s: %s", e.Status, e.Code, e.Message)
	}
	if e.Code != "" {
		return fmt.Sprintf("Atlas said %d %s", e.Status, e.Code)
	}
	return fmt.Sprintf("Atlas said %d", e.Status)
}

// StatusOf returns the HTTP status of an *Error, else 0.
func StatusOf(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// do sends one JSON call, refreshing the JWT once on a 401.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	for attempt := 0; ; attempt++ {
		jwt, err := c.Tokens.Token(ctx)
		if err != nil {
			return err
		}
		var rd io.Reader
		if payload != nil {
			rd = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.Base+path, rd)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+jwt)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err // never echo the URL
			}
			return fmt.Errorf("could not reach Atlas ingest: %w", err)
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			c.Tokens.Invalidate()
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			e := &Error{Status: resp.StatusCode}
			var env struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(b, &env) == nil {
				e.Code, e.Message = env.Error.Code, env.Error.Message
			}
			return e
		}
		if out != nil && len(bytes.TrimSpace(b)) > 0 {
			if err := json.Unmarshal(b, out); err != nil {
				return fmt.Errorf("unreadable answer from Atlas ingest: %w", err)
			}
		}
		return nil
	}
}

// Workspace is a cloud Project.
type Workspace struct {
	ID            string  `json:"id"`
	Slug          string  `json:"slug"`
	Name          *string `json:"name,omitempty"`
	RootCommitSHA *string `json:"rootCommitSha,omitempty"`
	GitURL        *string `json:"gitUrl,omitempty"`
	Visibility    *string `json:"visibility,omitempty"`
	// Kind is "group" for a folder of repositories (server ADR-0032), absent
	// (empty) for a repository Project and from a server without groups.
	Kind string `json:"kind,omitempty"`
	// ParentID is the group this Project is in; nil at the top level.
	ParentID *string `json:"parentId,omitempty"`
}

// IsGroup reports a workspace group.
func (w Workspace) IsGroup() bool { return w.Kind == "group" }

// Parent is the group this Project is in, "" when none.
func (w Workspace) Parent() string {
	if w.ParentID == nil {
		return ""
	}
	return *w.ParentID
}

// Label is the name, else the slug.
func (w Workspace) Label() string {
	if w.Name != nil && *w.Name != "" {
		return *w.Name
	}
	return w.Slug
}

// Workspaces lists an organisation's cloud Projects.
func (c *Client) Workspaces(ctx context.Context, orgID string) ([]Workspace, error) {
	reg, err := c.Registry(ctx, orgID)
	return reg.Workspaces, err
}

// Registry is GET /workspaces: the Projects, and whether the organisation
// may group them (server ADR-0032; false from a server without groups).
type Registry struct {
	Workspaces []Workspace `json:"workspaces"`
	Groups     bool        `json:"groups"`
}

// Find is the Project with this id, if listed.
func (r Registry) Find(id string) (Workspace, bool) {
	for _, w := range r.Workspaces {
		if w.ID == id {
			return w, true
		}
	}
	return Workspace{}, false
}

// Registry lists an organisation's cloud Projects and its group capability.
func (c *Client) Registry(ctx context.Context, orgID string) (Registry, error) {
	var out Registry
	err := c.do(ctx, http.MethodGet, "/workspaces?orgId="+url.QueryEscape(orgID), nil, &out)
	return out, err
}

// UpdateRequest is PATCH /workspaces/{id}. Only the group fields the CLI
// sends are here; nil is left out.
type UpdateRequest struct {
	// Kind "group" promotes a Project registered by name to a group.
	Kind *string `json:"kind,omitempty"`
	// ParentID puts the Project in a group.
	ParentID *string `json:"parentId,omitempty"`
	// Ungroup takes it out of its group (parentId null); ParentID wins.
	Ungroup bool `json:"-"`
}

// MarshalJSON sends parentId null for Ungroup.
func (r UpdateRequest) MarshalJSON() ([]byte, error) {
	m := map[string]any{}
	if r.Kind != nil {
		m["kind"] = *r.Kind
	}
	switch {
	case r.ParentID != nil:
		m["parentId"] = *r.ParentID
	case r.Ungroup:
		m["parentId"] = nil
	}
	return json.Marshal(m)
}

// Update changes a cloud Project and returns it as it now is.
func (c *Client) Update(ctx context.Context, orgID, id string, req UpdateRequest) (Workspace, error) {
	var out struct {
		Workspace Workspace `json:"workspace"`
	}
	err := c.do(ctx, http.MethodPatch, "/workspaces/"+url.PathEscape(id)+"?org="+url.QueryEscape(orgID), req, &out)
	return out.Workspace, err
}

// CodeOf is the server's error code of err ("not_promotable", "group_full",
// ...), "" when err is not an answer from the server.
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// SlugAvailable asks whether a Project slug is free in an organisation. A 409
// also means taken.
func (c *Client) SlugAvailable(ctx context.Context, orgID, slug string) (bool, error) {
	a, err := c.SlugCheck(ctx, orgID, slug)
	return a.Available, err
}

// SlugAnswer is GET /workspaces/slug-available whole.
type SlugAnswer struct {
	Available bool `json:"available"`
	// Reason says why a slug is taken where the server knows: SlugHeldByDeleted
	// when only a deleted Project holds it (server ADR-0033). Empty otherwise,
	// and from a server that predates it.
	Reason string `json:"reason,omitempty"`
}

// SlugHeldByDeleted is the reason a slug only a deleted Project holds is taken:
// deleting that Project permanently frees it.
const SlugHeldByDeleted = "deleted"

// SlugCheck is SlugAvailable with the reason a slug is taken.
func (c *Client) SlugCheck(ctx context.Context, orgID, slug string) (SlugAnswer, error) {
	var out SlugAnswer
	err := c.do(ctx, http.MethodGet, "/workspaces/slug-available?orgId="+url.QueryEscape(orgID)+"&slug="+url.QueryEscape(slug), nil, &out)
	if StatusOf(err) == http.StatusConflict {
		return SlugAnswer{}, nil
	}
	return out, err
}

// CreateRequest is POST /workspaces. Optional fields are omitted, never null.
type CreateRequest struct {
	OrgID         string  `json:"orgId"`
	Slug          string  `json:"slug"`
	Visibility    string  `json:"visibility"` // "org" | "restricted"
	Name          *string `json:"name,omitempty"`
	RootCommitSHA *string `json:"rootCommitSha,omitempty"`
	GitURL        *string `json:"gitUrl,omitempty"`
	// ParentID creates it in a group; a server without groups ignores it.
	ParentID *string `json:"parentId,omitempty"`
}

// ErrSlugTaken is a 409 on create.
var ErrSlugTaken = errors.New("that Project handle is taken in this organisation")

// Create makes a cloud Project and returns its id.
func (c *Client) Create(ctx context.Context, req CreateRequest) (string, error) {
	id, _, err := c.CreateProject(ctx, req)
	return id, err
}

// CreateProject makes a cloud Project and returns its id and the slug the
// server registered it under: in a group that is the group's slug, a hyphen
// and the one sent (server ADR-0032, amended). A server that echoes none is
// read as having kept the one sent.
func (c *Client) CreateProject(ctx context.Context, req CreateRequest) (string, string, error) {
	var out struct {
		WorkspaceID string `json:"workspaceId"`
		ID          string `json:"id"`
		Slug        string `json:"slug"`
	}
	err := c.do(ctx, http.MethodPost, "/workspaces", req, &out)
	if StatusOf(err) == http.StatusConflict {
		return "", "", ErrSlugTaken
	}
	if err != nil {
		return "", "", err
	}
	slug := out.Slug
	if slug == "" {
		slug = req.Slug
	}
	if out.WorkspaceID != "" {
		return out.WorkspaceID, slug, nil
	}
	if out.ID != "" {
		return out.ID, slug, nil
	}
	return "", "", errors.New("the ingest server created the Project but returned no id")
}

// MemberSlug is the slug of a Project in a workspace: the workspace's slug,
// a hyphen, the Project's own (server ADR-0032, amended). One that already
// starts with the workspace's is left as it is.
func MemberSlug(workspaceSlug, slug string) string {
	if workspaceSlug == "" || strings.HasPrefix(slug, workspaceSlug+"-") {
		return slug
	}
	return workspaceSlug + "-" + slug
}

// ConnectRequest is POST /workspaces/connect.
type ConnectRequest struct {
	OrgID         string  `json:"orgId"`
	Create        bool    `json:"create"`
	WorkspaceID   *string `json:"workspaceId,omitempty"`
	Slug          *string `json:"slug,omitempty"`
	RootCommitSHA *string `json:"rootCommitSha,omitempty"`
	GitURL        *string `json:"gitUrl,omitempty"`
}

// ConnectResult is the server's match: Status "connected" with WorkspaceID
// and Reason, "ambiguous" with Candidates, or anything else for no match.
type ConnectResult struct {
	Status      string      `json:"status"`
	WorkspaceID string      `json:"workspaceId"`
	Slug        *string     `json:"slug"`
	Reason      string      `json:"reason"`
	Candidates  []Workspace `json:"candidates"`
	// ParentID is the connected Project's group, where the organisation has
	// groups; nil at the top level and from a server without them.
	ParentID *string `json:"parentId"`
}

// Connect lets the server match this repository to a Project.
func (c *Client) Connect(ctx context.Context, req ConnectRequest) (*ConnectResult, error) {
	var out ConnectResult
	if err := c.do(ctx, http.MethodPost, "/workspaces/connect", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
