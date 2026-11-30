// Package opencode is the only place that talks to the opencode server.
package opencode

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

type Gateway struct {
	baseURL    string
	authHeader string
	directory  string
	dirMu      sync.RWMutex
	client     *http.Client
	stream     *http.Client
	log        interface {
		Debug(string, ...any)
	}
}

func NewGateway(baseURL, username, password, directory string, loggers ...interface {
	Debug(string, ...any)
}) *Gateway {
	if username == "" {
		username = "opencode"
	}
	// The JS gateway uses OPENCODE_CWD || process.cwd(). Our config leaves CWD
	// empty when OPENCODE_CWD is unset, so fall back to the process directory —
	// otherwise /api/session gets `directory=` and the server returns 500.
	if directory == "" {
		if wd, err := os.Getwd(); err == nil {
			directory = wd
		}
	}
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(username+":"+password))
	gateway := &Gateway{
		baseURL:    strings.TrimRight(baseURL, "/"),
		authHeader: auth,
		directory:  directory,
		client:     &http.Client{Timeout: 30 * time.Second},
		stream:     &http.Client{},
	}
	if len(loggers) > 0 {
		gateway.log = loggers[0]
	}
	return gateway
}

func (g *Gateway) Directory() string {
	g.dirMu.RLock()
	defer g.dirMu.RUnlock()
	return g.directory
}

// SetDirectory changes the working directory used for session discovery,
// creation and model/agent lookups (the /项目 command).
func (g *Gateway) SetDirectory(dir string) {
	g.dirMu.Lock()
	defer g.dirMu.Unlock()
	g.directory = strings.TrimRight(strings.TrimSpace(dir), "/")
}

// dir is the read helper used by request builders.
func (g *Gateway) dir() string { return g.Directory() }

func (g *Gateway) BaseURL() string { return g.baseURL }

type apiError struct {
	Status int
	Body   string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("opencode API error %d: %s", e.Status, e.Body)
}

// request performs an HTTP request and unwraps the `{ data: ... }` envelope.
func (g *Gateway) request(ctx context.Context, method, path string, query url.Values, body any) (json.RawMessage, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	u := g.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", g.authHeader)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client.Do(req)
	if err != nil {
		if g.log != nil {
			g.log.Debug("opencode HTTP %s %s failed: %v", method, path, err)
		}
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if g.log != nil {
		g.log.Debug("opencode HTTP %s %s status=%d bytes=%d", method, path, resp.StatusCode, len(raw))
	}
	if resp.StatusCode >= 400 {
		return nil, &apiError{Status: resp.StatusCode, Body: string(raw)}
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if len(raw) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		// Some endpoints return a bare array/object.
		return json.RawMessage(raw), nil
	}
	if len(envelope.Data) > 0 {
		return envelope.Data, nil
	}
	return json.RawMessage(raw), nil
}

type Session struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Agent    string `json:"agent"`
	ParentID string `json:"parentID"`
	Model    struct {
		ProviderID string `json:"providerID"`
		ID         string `json:"id"`
		Variant    string `json:"variant,omitempty"`
	} `json:"model"`
	Location struct {
		Directory string `json:"directory"`
	} `json:"location"`
	Time struct {
		Created int64 `json:"created"`
		Updated int64 `json:"updated"`
		Idle    int64 `json:"idle"`
	} `json:"time"`
}

func (g *Gateway) ListSessions(ctx context.Context, parentID string) ([]Session, error) {
	q := url.Values{}
	q.Set("directory", g.dir())
	if parentID != "" {
		q.Set("parentID", parentID)
	}
	raw, err := g.request(ctx, http.MethodGet, "/api/session", q, nil)
	if err != nil {
		return nil, err
	}
	var out []Session
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListAllSessions lists sessions without a directory filter, mirroring the JS
// listAllSessions(). Useful when the server's cwd differs from ours.
func (g *Gateway) ListAllSessions(ctx context.Context) ([]Session, error) {
	raw, err := g.request(ctx, http.MethodGet, "/api/session", nil, nil)
	if err != nil {
		return nil, err
	}
	var out []Session
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (g *Gateway) GetSession(ctx context.Context, id string) (*Session, error) {
	raw, err := g.request(ctx, http.MethodGet, "/api/session/"+url.PathEscape(id), nil, nil)
	if err != nil {
		if ae, ok := err.(*apiError); ok && ae.Status == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	var out Session
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (g *Gateway) CreateSession(ctx context.Context, title string) (*Session, error) {
	body := map[string]any{"title": title}
	if dir := g.dir(); dir != "" {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			body["location"] = map[string]string{"directory": dir}
		}
	}
	raw, err := g.request(ctx, http.MethodPost, "/api/session", nil, body)
	if err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}
	var out Session
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode create session response: %w (body=%s)", err, string(raw))
	}
	return &out, nil
}

// SendPrompt posts a user prompt. The real API field is `text`, not `prompt`.
func (g *Gateway) SendPrompt(ctx context.Context, sessionID, text string, files []map[string]string) error {
	body := map[string]any{"text": text}
	if len(files) > 0 {
		body["files"] = files
	}
	_, err := g.request(ctx, http.MethodPost, "/api/session/"+url.PathEscape(sessionID)+"/prompt", nil, body)
	return err
}

func (g *Gateway) Messages(ctx context.Context, sessionID string, limit int, order string) ([]json.RawMessage, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", fmt.Sprint(limit))
	}
	if order != "" {
		q.Set("order", order)
	}
	raw, err := g.request(ctx, http.MethodGet, "/api/session/"+url.PathEscape(sessionID)+"/message", q, nil)
	if err != nil {
		return nil, err
	}
	var out []json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (g *Gateway) ActiveStatuses(ctx context.Context) (map[string]struct {
	Type string `json:"type"`
}, error) {
	raw, err := g.request(ctx, http.MethodGet, "/api/session/active", nil, nil)
	if err != nil {
		return nil, err
	}
	var out map[string]struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (g *Gateway) Abort(ctx context.Context, sessionID string) error {
	_, err := g.request(ctx, http.MethodPost, "/api/session/"+url.PathEscape(sessionID)+"/interrupt", nil, nil)
	return err
}

func (g *Gateway) Ping(ctx context.Context) error {
	_, err := g.request(ctx, http.MethodGet, "/api/session/active", nil, nil)
	return err
}

// Model is a simplified model reference from /api/model.
type Model struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
	Name       string `json:"name"`
	Enabled    *bool  `json:"enabled,omitempty"`
	Variants   []struct {
		ID string `json:"id"`
	} `json:"variants,omitempty"`
	Context struct {
		Context int `json:"context"`
	} `json:"limit"`
}

func (g *Gateway) ListModels(ctx context.Context) ([]Model, error) {
	q := url.Values{}
	q.Set("location[directory]", g.dir())
	raw, err := g.request(ctx, http.MethodGet, "/api/model", q, nil)
	if err != nil {
		return nil, err
	}
	var out []Model
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}
