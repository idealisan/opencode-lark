package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// Children returns child sessions of a parent.
func (g *Gateway) Children(ctx context.Context, parentID string) ([]Session, error) {
	q := url.Values{}
	q.Set("parentID", parentID)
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

// SendCommand runs one of opencode's own commands (e.g. /review) in a session.
// opencode v2.4.2 requires body fields "name" and "text" (additionalProperties
// false); the old {command, arguments} shape is rejected with 400.
func (g *Gateway) SendCommand(ctx context.Context, sessionID, command, arguments string) error {
	body := map[string]any{"name": command}
	if arguments != "" {
		body["text"] = arguments
	}
	_, err := g.request(ctx, http.MethodPost,
		"/api/session/"+url.PathEscape(sessionID)+"/command", nil, body)
	return err
}

func (g *Gateway) SwitchAgent(ctx context.Context, sessionID, agent string) error {
	_, err := g.request(ctx, http.MethodPost, "/api/session/"+url.PathEscape(sessionID)+"/agent", nil,
		map[string]string{"agent": agent})
	return err
}

func (g *Gateway) CompactSession(ctx context.Context, sessionID string) error {
	_, err := g.request(ctx, http.MethodPost, "/api/session/"+url.PathEscape(sessionID)+"/compact", nil, map[string]any{})
	return err
}

func (g *Gateway) SwitchModel(ctx context.Context, sessionID, modelID, providerID, variant string) error {
	model := map[string]any{"id": modelID, "providerID": providerID}
	if variant != "" {
		model["variant"] = variant
	}
	_, err := g.request(ctx, http.MethodPost, "/api/session/"+url.PathEscape(sessionID)+"/model", nil,
		map[string]any{"model": model})
	return err
}

type PermissionRequest struct {
	ID        string   `json:"id"`
	SessionID string   `json:"sessionID"`
	Action    string   `json:"action"`
	Resources []string `json:"resources"`
}

func (g *Gateway) ListPermissions(ctx context.Context) ([]PermissionRequest, error) {
	q := url.Values{}
	q.Set("location[directory]", g.dir())
	raw, err := g.request(ctx, http.MethodGet, "/api/permission/request", q, nil)
	if err != nil {
		return nil, err
	}
	var out []PermissionRequest
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (g *Gateway) ReplyPermission(ctx context.Context, sessionID, requestID, decision, message string) error {
	body := map[string]any{"decision": decision}
	if message != "" {
		body["message"] = message
	}
	_, err := g.request(ctx, http.MethodPost,
		"/api/session/"+url.PathEscape(sessionID)+"/permission/"+url.PathEscape(requestID)+"/reply", nil, body)
	return err
}

type QuestionRequest struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
}

func (g *Gateway) ListQuestions(ctx context.Context) ([]QuestionRequest, error) {
	q := url.Values{}
	q.Set("location[directory]", g.dir())
	raw, err := g.request(ctx, http.MethodGet, "/api/question/request", q, nil)
	if err != nil {
		if ae, ok := err.(*apiError); ok && ae.Status == http.StatusNotFound {
			return []QuestionRequest{}, nil
		}
		return nil, err
	}
	var out []QuestionRequest
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (g *Gateway) ReplyQuestion(ctx context.Context, sessionID, requestID string, answers [][]string) error {
	_, err := g.request(ctx, http.MethodPost,
		"/api/session/"+url.PathEscape(sessionID)+"/question/"+url.PathEscape(requestID)+"/reply", nil,
		map[string]any{"answers": answers})
	return err
}

type FormOption struct {
	Label       string `json:"label"`
	Value       string `json:"value"`
	Description string `json:"description,omitempty"`
}

type FormField struct {
	Key         string       `json:"key"`
	Type        string       `json:"type"`
	Title       string       `json:"title,omitempty"`
	Description string       `json:"description,omitempty"`
	Required    bool         `json:"required,omitempty"`
	Options     []FormOption `json:"options,omitempty"`
	Custom      bool         `json:"custom,omitempty"`
}

type FormInfo struct {
	ID        string      `json:"id"`
	SessionID string      `json:"sessionID"`
	Title     string      `json:"title"`
	Fields    []FormField `json:"fields"`
}

func (g *Gateway) ListForms(ctx context.Context) ([]FormInfo, error) {
	q := url.Values{}
	q.Set("location[directory]", g.dir())
	raw, err := g.request(ctx, http.MethodGet, "/api/form", q, nil)
	if err != nil {
		return nil, err
	}
	var out []FormInfo
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (g *Gateway) GetForm(ctx context.Context, sessionID, formID string) (*FormInfo, error) {
	raw, err := g.request(ctx, http.MethodGet,
		"/api/session/"+url.PathEscape(sessionID)+"/form/"+url.PathEscape(formID), nil, nil)
	if err != nil {
		if ae, ok := err.(*apiError); ok && ae.Status == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	var out FormInfo
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (g *Gateway) ReplyForm(ctx context.Context, sessionID, formID string, answer map[string]any) error {
	_, err := g.request(ctx, http.MethodPost,
		"/api/session/"+url.PathEscape(sessionID)+"/form/"+url.PathEscape(formID)+"/reply", nil,
		map[string]any{"answer": answer})
	return err
}

type CommandRef struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

func (g *Gateway) Commands(ctx context.Context) ([]CommandRef, error) {
	q := url.Values{}
	q.Set("location[directory]", g.dir())
	raw, err := g.request(ctx, http.MethodGet, "/api/command", q, nil)
	if err != nil {
		return nil, err
	}
	var out []CommandRef
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

type AgentInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

func (g *Gateway) ListAgents(ctx context.Context) ([]AgentInfo, error) {
	q := url.Values{}
	q.Set("location[directory]", g.dir())
	raw, err := g.request(ctx, http.MethodGet, "/api/agent", q, nil)
	if err != nil {
		return nil, err
	}
	var out []AgentInfo
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// WarmModelLimits caches the model list so the first card knows the context window.
func (g *Gateway) WarmModelLimits(ctx context.Context) {
	_, _ = g.ListModels(ctx)
}
