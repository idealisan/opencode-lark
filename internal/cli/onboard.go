// Package cli implements the interactive setup wizard and QR onboarding.
package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/larksuite/oapi-sdk-go/v3/scene/registration"
	qrcode "github.com/skip2/go-qrcode"

	"github.com/idealisan/opencode-lark-go/internal/types"
)

type OnboardResult struct {
	AppID     string
	AppSecret string
	Domain    types.FeishuDomain
	BotName   string
}

// QrRegister uses the official SDK's device-code flow. The SDK starts on the
// Feishu accounts host and switches to Lark when tenant_brand says so — exactly
// the behaviour that was verified to work. The requested domain is ignored for
// the flow itself; the platform comes from the server's tenant_brand.
func QrRegister(ctx context.Context, _ types.FeishuDomain, onURL func(string), timeout time.Duration) (*OnboardResult, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	result, err := registration.RegisterApp(ctx, &registration.Options{
		// Pre-subscribe what the bridge needs so a newly-created app works.
		Addons: &registration.AppAddons{
			Preset: func() *bool { b := false; return &b }(),
			Scopes: registration.AppAddonsScopes{
				Tenant: []string{
					"im:message:send_as_bot",
					"im:message.p2p_msg:readonly",
					"im:message.group_msg:readonly",
				},
			},
			Events: registration.AppAddonsEvents{
				Items: registration.AppAddonsEventItems{
					Tenant: []string{"im.message.receive_v1"},
				},
			},
			Callbacks: registration.AppAddonsCallbacks{
				Items: []string{"card.action.trigger"},
			},
		},
		OnQRCode: func(info *registration.QRCodeInfo) {
			if info == nil {
				return
			}
			if onURL != nil {
				onURL(info.URL)
			}
			fmt.Print(renderQrSmall(info.URL))
		},
	})
	if err != nil {
		return nil, err
	}
	if result == nil || result.ClientID == "" || result.ClientSecret == "" {
		return nil, nil
	}

	domain := types.DomainFeishu
	if result.UserInfo != nil && strings.EqualFold(result.UserInfo.TenantBrand, "lark") {
		domain = types.DomainLark
	}
	return &OnboardResult{
		AppID:     result.ClientID,
		AppSecret: result.ClientSecret,
		Domain:    domain,
	}, nil
}

// renderQrSmall renders a terminal QR with the same palette and quiet zone as
// qrcode-terminal's small mode, so the phone scans the exact same URL.
func renderQrSmall(url string) string {
	q, err := qrcode.New(url, qrcode.Low)
	if err != nil {
		return url + "\n"
	}
	bits := q.Bitmap()
	n := len(bits)
	odd := n%2 == 1
	rows := make([][]bool, n)
	copy(rows, bits)
	if odd {
		rows = append(rows, make([]bool, n))
	}
	const (
		whiteAll   = "█"
		whiteBlack = "▀"
		blackWhite = "▄"
		blackAll   = " "
	)
	var b strings.Builder
	b.WriteString(strings.Repeat(blackWhite, n+3))
	b.WriteString("\n")
	for y := 0; y < n; y += 2 {
		b.WriteString(whiteAll)
		for x := 0; x < n; x++ {
			top, bottom := rows[y][x], rows[y+1][x]
			switch {
			case !top && !bottom:
				b.WriteString(whiteAll)
			case !top && bottom:
				b.WriteString(whiteBlack)
			case top && !bottom:
				b.WriteString(blackWhite)
			default:
				b.WriteString(blackAll)
			}
		}
		b.WriteString(whiteAll)
		b.WriteString("\n")
	}
	if !odd {
		b.WriteString(strings.Repeat(whiteBlack, n+3))
		b.WriteString("\n")
	}
	return b.String()
}
