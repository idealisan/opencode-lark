// Package feishu implements Feishu/Lark REST and WebSocket I/O.
package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/idealisan/opencode-lark-go/internal/types"
)

type Client struct {
	appID     string
	appSecret string
	base      string
	client    *http.Client
	log       interface {
		Debug(string, ...any)
		Warn(string, ...any)
	}

	mu        sync.Mutex
	token     string
	expiresAt time.Time
	refreshMu sync.Mutex

	userMu sync.Mutex
	users  map[string]cachedUserName
}

type cachedUserName struct {
	name      string
	expiresAt time.Time
}

const userInfoTTL = 10 * time.Minute

type Option func(*Client)

func WithLogger(l interface {
	Debug(string, ...any)
	Warn(string, ...any)
}) Option {
	return func(c *Client) { c.log = l }
}

func NewClient(appID, appSecret string, domain types.FeishuDomain, opts ...Option) *Client {
	c := &Client{
		appID:     appID,
		appSecret: appSecret,
		base:      APIBase(domain),
		client:    &http.Client{Timeout: 15 * time.Second},
		users:     make(map[string]cachedUserName),
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

type apiResponse struct {
	Code              int             `json:"code"`
	Msg               string          `json:"msg"`
	Data              json.RawMessage `json:"data"`
	Bot               json.RawMessage `json:"bot"`
	TenantAccessToken string          `json:"tenant_access_token"`
	Expire            int             `json:"expire"`
}

func (c *Client) warn(format string, args ...any) {
	if c != nil && c.log != nil {
		c.log.Warn(format, args...)
	}
}

func (c *Client) debug(format string, args ...any) {
	if c != nil && c.log != nil {
		c.log.Debug(format, args...)
	}
}

// Token returns a valid tenant_access_token, refreshing 5 minutes early.
func (c *Client) Token(ctx context.Context) (string, error) {
	c.mu.Lock()
	if c.token != "" && time.Until(c.expiresAt) > 5*time.Minute {
		t := c.token
		c.mu.Unlock()
		return t, nil
	}
	c.mu.Unlock()

	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	c.mu.Lock()
	if c.token != "" && time.Until(c.expiresAt) > 5*time.Minute {
		t := c.token
		c.mu.Unlock()
		return t, nil
	}
	c.mu.Unlock()

	body := map[string]string{"app_id": c.appID, "app_secret": c.appSecret}
	data, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.base+"/auth/v3/tenant_access_token/internal", bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("Feishu token API: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out apiResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	if out.Code != 0 || out.TenantAccessToken == "" {
		return "", fmt.Errorf("failed to get tenant_access_token: %s", out.Msg)
	}
	c.mu.Lock()
	c.token = out.TenantAccessToken
	c.expiresAt = time.Now().Add(time.Duration(out.Expire) * time.Second)
	c.mu.Unlock()
	return c.token, nil
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// retryAfterDelay parses the Retry-After header (seconds or HTTP-date).
// A zero duration means "not specified", so the caller falls back to
// exponential backoff. The cap keeps an unreasonable value from stalling the
// bridge for a long time.
func retryAfterDelay(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	const maxDelay = 30 * time.Second
	if secs, err := strconv.Atoi(v); err == nil {
		if secs <= 0 {
			return 0
		}
		d := time.Duration(secs) * time.Second
		if d > maxDelay {
			d = maxDelay
		}
		return d
	}
	if t, err := http.ParseTime(v); err == nil {
		d := time.Until(t)
		if d <= 0 {
			return 0
		}
		if d > maxDelay {
			d = maxDelay
		}
		return d
	}
	return 0
}

// request performs an authenticated API call and returns the raw envelope.
func (c *Client) request(ctx context.Context, method, path string, query url.Values, body any) (*apiResponse, error) {
	var attempt int      // network errors / token refresh
	var rateAttempts int // HTTP 429 or Feishu code 99991400
	const maxRateRetries = 3
	for {
		token, err := c.Token(ctx)
		if err != nil {
			return nil, err
		}
		var reader io.Reader
		if body != nil {
			data, err := json.Marshal(body)
			if err != nil {
				return nil, err
			}
			reader = bytes.NewReader(data)
		}
		u := c.base + path
		if len(query) > 0 {
			u += "?" + query.Encode()
		}
		req, err := http.NewRequestWithContext(ctx, method, u, reader)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.client.Do(req)
		if err != nil {
			if attempt < 2 && isNetworkError(err) {
				attempt++
				if err := sleepContext(ctx, time.Duration(300*attempt)*time.Millisecond); err != nil {
					return nil, err
				}
				continue
			}
			return nil, err
		}
		raw, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var out apiResponse
		parseErr := json.Unmarshal(raw, &out)

		// Streaming cards PATCH every ~350ms and easily hit Feishu's QPS
		// limits. Retry 429 / 99991400 with Retry-After or exponential backoff.
		if resp.StatusCode == http.StatusTooManyRequests || (parseErr == nil && out.Code == 99991400) {
			if rateAttempts >= maxRateRetries {
				return nil, fmt.Errorf("Feishu API %s %s: rate limited after %d retries (HTTP %d, code=%d msg=%s): %s",
					method, path, maxRateRetries, resp.StatusCode, out.Code, out.Msg, strings.TrimSpace(string(raw)))
			}
			delay := retryAfterDelay(resp.Header.Get("Retry-After"))
			if delay <= 0 {
				delay = time.Duration(500*(1<<rateAttempts)) * time.Millisecond
			}
			rateAttempts++
			c.warn("feishu api %s %s: rate limited (HTTP %d code=%d), retry %d/%d in %s",
				method, path, resp.StatusCode, out.Code, rateAttempts, maxRateRetries, delay)
			if err := sleepContext(ctx, delay); err != nil {
				return nil, err
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("Feishu API %s %s: HTTP %d: %s",
				method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		if parseErr != nil {
			return nil, parseErr
		}
		if out.Code == 99991663 && attempt < 1 {
			c.mu.Lock()
			c.token = ""
			c.mu.Unlock()
			attempt++
			continue
		}
		if out.Code != 0 {
			c.warn("feishu api %s %s: code=%d msg=%s", method, path, out.Code, out.Msg)
			return nil, fmt.Errorf("Feishu API %s %s: code=%d msg=%s", method, path, out.Code, out.Msg)
		}
		return &out, nil
	}
}

func isNetworkError(err error) bool {
	s := strings.ToLower(err.Error())
	for _, k := range []string{"eai_again", "enotfound", "econnreset", "econnrefused", "etimedout", "timeout", "network", "socket hang up"} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

// SendMessage sends a message. content must be a JSON string.
func (c *Client) SendMessage(ctx context.Context, chatID, msgType, content string) (string, error) {
	q := url.Values{}
	q.Set("receive_id_type", "chat_id")
	out, err := c.request(ctx, http.MethodPost, "/im/v1/messages", q, map[string]string{
		"receive_id": chatID,
		"msg_type":   msgType,
		"content":    content,
	})
	if err != nil {
		return "", err
	}
	var d struct {
		MessageID string `json:"message_id"`
	}
	json.Unmarshal(out.Data, &d)
	return d.MessageID, nil
}

func (c *Client) ReplyMessage(ctx context.Context, messageID, msgType, content string) (string, error) {
	out, err := c.request(ctx, http.MethodPost, "/im/v1/messages/"+url.PathEscape(messageID)+"/reply", nil, map[string]string{
		"msg_type": msgType,
		"content":  content,
	})
	if err != nil {
		return "", err
	}
	var d struct {
		MessageID string `json:"message_id"`
	}
	json.Unmarshal(out.Data, &d)
	return d.MessageID, nil
}

// UpdateMessage patches a message in place (card streaming).
func (c *Client) UpdateMessage(ctx context.Context, messageID, content string) error {
	_, err := c.request(ctx, http.MethodPatch, "/im/v1/messages/"+url.PathEscape(messageID), nil, map[string]string{
		"content": content,
	})
	return err
}

func (c *Client) AddReaction(ctx context.Context, messageID, emoji string) (string, error) {
	out, err := c.request(ctx, http.MethodPost, "/im/v1/messages/"+url.PathEscape(messageID)+"/reactions", nil,
		map[string]any{"reaction_type": map[string]string{"emoji_type": emoji}})
	if err != nil {
		return "", err
	}
	var data struct {
		ReactionID string `json:"reaction_id"`
	}
	if err := json.Unmarshal(out.Data, &data); err != nil {
		return "", err
	}
	if data.ReactionID == "" {
		return "", fmt.Errorf("Feishu add reaction: missing reaction_id")
	}
	return data.ReactionID, nil
}

func (c *Client) DeleteReaction(ctx context.Context, messageID, reactionID string) error {
	_, err := c.request(ctx, http.MethodDelete,
		"/im/v1/messages/"+url.PathEscape(messageID)+"/reactions/"+url.PathEscape(reactionID), nil, nil)
	return err
}

type ChatInfo struct {
	Name      string `json:"name"`
	ChatType  string `json:"chat_type"`
	UserCount int    `json:"user_count"`
}

func (c *Client) GetChatInfo(ctx context.Context, chatID string) (*ChatInfo, error) {
	out, err := c.request(ctx, http.MethodGet, "/im/v1/chats/"+url.PathEscape(chatID), nil, nil)
	if err != nil {
		return nil, err
	}
	var info ChatInfo
	if err := json.Unmarshal(out.Data, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// GetMessage fetches a single message by ID, used to include quoted-message
// context that arrives as a parent/root reference rather than inline text.
func (c *Client) GetMessage(ctx context.Context, messageID string) (*types.FeishuMessage, error) {
	out, err := c.request(ctx, http.MethodGet, "/im/v1/messages/"+url.PathEscape(messageID), nil, nil)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		types.FeishuMessage
		Body struct {
			Content string `json:"content"`
		} `json:"body"`
	}
	if err := json.Unmarshal(out.Data, &envelope); err != nil {
		return nil, err
	}
	msg := envelope.FeishuMessage
	if msg.Content == "" {
		msg.Content = envelope.Body.Content // some endpoints nest content under body
	}
	var body struct {
		Text string `json:"text"`
	}
	if json.Unmarshal([]byte(msg.Content), &body) == nil {
		msg.Text = body.Text
	}
	return &msg, nil
}

// GetUserInfo resolves an open_id to a display name. Results are cached for
// userInfoTTL to avoid a contact API call for every inbound group message.
func (c *Client) GetUserInfo(ctx context.Context, openID string) (string, error) {
	if openID == "" {
		return "", fmt.Errorf("GetUserInfo: empty open_id")
	}
	c.userMu.Lock()
	if entry, ok := c.users[openID]; ok && time.Now().Before(entry.expiresAt) {
		name := entry.name
		c.userMu.Unlock()
		return name, nil
	}
	c.userMu.Unlock()

	q := url.Values{}
	q.Set("user_id_type", "open_id")
	out, err := c.request(ctx, http.MethodGet, "/contact/v3/users/"+url.PathEscape(openID), q, nil)
	if err != nil {
		return "", err
	}
	var d struct {
		User struct {
			Name string `json:"name"`
		} `json:"user"`
	}
	if err := json.Unmarshal(out.Data, &d); err != nil {
		return "", err
	}
	c.userMu.Lock()
	if c.users == nil {
		c.users = make(map[string]cachedUserName)
	}
	c.users[openID] = cachedUserName{name: d.User.Name, expiresAt: time.Now().Add(userInfoTTL)}
	c.userMu.Unlock()
	return d.User.Name, nil
}

type BotInfo struct {
	OpenID  string `json:"open_id"`
	AppName string `json:"app_name"`
}

func (c *Client) GetBotInfo(ctx context.Context) (*BotInfo, error) {
	out, err := c.request(ctx, http.MethodGet, "/bot/v3/info", nil, nil)
	if err != nil {
		return nil, err
	}
	// The bot object sits at the top level of the response.
	raw := out.Bot
	if len(raw) == 0 {
		var d struct {
			Bot json.RawMessage `json:"bot"`
		}
		json.Unmarshal(out.Data, &d)
		raw = d.Bot
	}
	var info BotInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// UploadImage uploads an image and returns its image_key.
func (c *Client) UploadImage(ctx context.Context, name string, data []byte, imageType string) (string, error) {
	if imageType == "" {
		imageType = "message"
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	w.WriteField("image_type", imageType)
	part, err := w.CreateFormFile("image", name)
	if err != nil {
		return "", err
	}
	part.Write(data)
	w.Close()
	token, err := c.Token(ctx)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/im/v1/images", &buf)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out apiResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || out.Code != 0 {
		return "", fmt.Errorf("Feishu upload image: HTTP %d code=%d msg=%s", resp.StatusCode, out.Code, out.Msg)
	}
	var d struct {
		ImageKey string `json:"image_key"`
	}
	if err := json.Unmarshal(out.Data, &d); err != nil {
		return "", err
	}
	if d.ImageKey == "" {
		return "", fmt.Errorf("Feishu upload image: missing image_key")
	}
	return d.ImageKey, nil
}

// UploadFile uploads a file and returns its file_key.
func (c *Client) UploadFile(ctx context.Context, name string, data []byte, fileType string) (string, error) {
	if fileType == "" {
		fileType = "stream"
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	w.WriteField("file_type", fileType)
	w.WriteField("file_name", name)
	part, err := w.CreateFormFile("file", name)
	if err != nil {
		return "", err
	}
	part.Write(data)
	w.Close()
	token, err := c.Token(ctx)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/im/v1/files", &buf)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out apiResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || out.Code != 0 {
		return "", fmt.Errorf("Feishu upload file: HTTP %d code=%d msg=%s", resp.StatusCode, out.Code, out.Msg)
	}
	var d struct {
		FileKey string `json:"file_key"`
	}
	if err := json.Unmarshal(out.Data, &d); err != nil {
		return "", err
	}
	if d.FileKey == "" {
		return "", fmt.Errorf("Feishu upload file: missing file_key")
	}
	return d.FileKey, nil
}

// DownloadResource fetches a Feishu-hosted file/image.
func (c *Client) DownloadResource(ctx context.Context, messageID, fileKey, typ string) ([]byte, string, error) {
	const maxBytes = 50 * 1024 * 1024
	q := url.Values{}
	q.Set("type", typ)
	path := "/im/v1/messages/" + url.PathEscape(messageID) + "/resources/" + url.PathEscape(fileKey)
	u := c.base + path + "?" + q.Encode()
	token, err := c.Token(ctx)
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		c.mu.Lock()
		c.token = ""
		c.mu.Unlock()
	}
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return nil, "", fmt.Errorf("download resource: HTTP %d: %s", resp.StatusCode, string(body))
	}
	// Read one byte past the limit so callers can detect an oversized
	// resource instead of silently receiving a truncated file.
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", err
	}
	filename := ""
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		if i := strings.Index(cd, "filename="); i >= 0 {
			filename = strings.Trim(strings.TrimSpace(cd[i+len("filename="):]), `"'`)
			if decoded, err := url.QueryUnescape(filename); err == nil {
				filename = decoded
			}
		}
	}
	return data, filename, nil
}
