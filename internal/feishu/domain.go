package feishu

import "github.com/idealisan/opencode-lark-go/internal/types"

// APIBase returns the Open Platform REST base for the selected platform.
// A Feishu app cannot use the Lark endpoint (and vice versa): doing so returns
// 1000040351 "Incorrect domain name" on the WebSocket callback.
func APIBase(d types.FeishuDomain) string {
	if d == types.DomainLark {
		return "https://open.larksuite.com/open-apis"
	}
	return "https://open.feishu.cn/open-apis"
}

// AccountsBase is the QR device-registration endpoint family.
func AccountsBase(d types.FeishuDomain) string {
	if d == types.DomainLark {
		return "https://accounts.larksuite.com"
	}
	return "https://accounts.feishu.cn"
}
