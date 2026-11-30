// Package types holds the shared data structures used across the Go bridge.
package types

// FeishuDomain is the platform / API endpoint family.
type FeishuDomain string

const (
	DomainFeishu FeishuDomain = "feishu"
	DomainLark   FeishuDomain = "lark"
)

// FeishuMessageEvent is the normalized inbound message event.
type FeishuMessageEvent struct {
	EventID   string          `json:"event_id"`
	EventType string          `json:"event_type"`
	ChatID    string          `json:"chat_id"`
	ChatType  string          `json:"chat_type"` // "p2p" | "group"
	MessageID string          `json:"message_id"`
	RootID    string          `json:"root_id,omitempty"`
	ParentID  string          `json:"parent_id,omitempty"`
	Sender    FeishuSender    `json:"sender"`
	Message   FeishuMessage   `json:"message"`
	Mentions  []FeishuMention `json:"mentions,omitempty"`
}

type FeishuSender struct {
	SenderID   FeishuSenderID `json:"sender_id"`
	SenderType string         `json:"sender_type"`
	TenantKey  string         `json:"tenant_key"`
}

type FeishuSenderID struct {
	OpenID string `json:"open_id"`
	UserID string `json:"user_id,omitempty"`
}

type FeishuMessage struct {
	MessageType string `json:"message_type"`
	Content     string `json:"content"`
	// Text is a convenience field: GetMessage fills it from the plain text in
	// Content so callers can render quoted messages without re-parsing JSON.
	Text string `json:"-"`
}

type FeishuMention struct {
	ID   FeishuMentionID `json:"id"`
	Name string          `json:"name,omitempty"`
	Key  string          `json:"key,omitempty"`
}

type FeishuMentionID struct {
	OpenID string `json:"open_id"`
}

// FeishuCardAction is a card button callback payload.
type FeishuCardAction struct {
	Action struct {
		Tag       string            `json:"tag"`
		Value     map[string]string `json:"value"`
		FormValue map[string]any    `json:"form_value,omitempty"`
	} `json:"action"`
	OpenMessageID string `json:"open_message_id"`
	OpenChatID    string `json:"open_chat_id"`
	EventID       string `json:"event_id,omitempty"`
	Operator      struct {
		OpenID string `json:"open_id"`
	} `json:"operator"`
}

// FileAttachment is a prompt attachment forwarded to opencode.
type FileAttachment struct {
	URI  string `json:"uri"`
	Name string `json:"name,omitempty"`
}

// SessionMapping is the thread -> opencode session binding.
type SessionMapping struct {
	FeishuKey  string
	SessionID  string
	Agent      string
	CreatedAt  int64
	LastActive int64
	IsBound    bool
}
