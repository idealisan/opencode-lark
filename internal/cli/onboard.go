// Package cli implements the interactive setup wizard and QR onboarding.
package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/idealisan/opencode-lark-go/internal/feishu"
	"github.com/idealisan/opencode-lark-go/internal/types"
)

type OnboardResult struct {
	AppID     string
	AppSecret string
	Domain    types.FeishuDomain
	BotName   string
}

type registrationResponse struct {
	SupportedAuthMethods    []string `json:"supported_auth_methods"`
	DeviceCode              string   `json:"device_code"`
	VerificationURI         string   `json:"verification_uri"`
	VerificationURIComplete string   `json:"verification_uri_complete"`
	Interval                int      `json:"interval"`
	ExpiresIn               int      `json:"expires_in"`
	ExpireIn                int      `json:"expire_in"`
	ClientID                string   `json:"client_id"`
	ClientSecret            string   `json:"client_secret"`
	UserInfo                struct {
		OpenID      string `json:"open_id"`
		TenantBrand string `json:"tenant_brand"`
	} `json:"user_info"`
	Error string `json:"error"`
}

func postRegistration(ctx context.Context, client *http.Client, accountsURL string, params url.Values) (*registrationResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		accountsURL+"/oauth/v1/app/registration", strings.NewReader(params.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out registrationResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// renderQrSmall renders a QR code with the same palette and quiet zone as
// qrcode-terminal's small mode, so what the phone scans matches the JS version.
func renderQrSmall(url string) string {
	q, err := qrcode.New(url, qrcode.Low)
	if err != nil {
		return url + "\n"
	}
	bits := q.Bitmap()
	n := len(bits)

	// qrcode-terminal pads an odd-sized symbol with one white row.
	odd := n%2 == 1
	rows := make([][]bool, n)
	copy(rows, bits)
	if odd {
		rows = append(rows, make([]bool, n)) // false = white
	}

	const (
		whiteAll   = "█" // both rows white
		whiteBlack = "▀" // top white, bottom black
		blackWhite = "▄" // top black, bottom white
		blackAll   = " " // both rows black
	)

	var b strings.Builder
	b.WriteString(strings.Repeat(blackWhite, n+3))
	b.WriteString("\n")
	for y := 0; y < n; y += 2 {
		b.WriteString(whiteAll) // left border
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
		b.WriteString(whiteAll) // right border
		b.WriteString("\n")
	}
	if !odd {
		b.WriteString(strings.Repeat(whiteBlack, n+3))
		b.WriteString("\n")
	}
	return b.String()
}

// QrRegister runs the device-code flow: init -> begin -> render QR -> poll.
// onURL is called with the verification URL so the wizard can display it.
func QrRegister(ctx context.Context, _ types.FeishuDomain, onURL func(string), timeout time.Duration) (*OnboardResult, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	// The device-code registration always starts on the Feishu accounts host,
	// exactly like the JS wizard (which calls qrRegister without a domain in
	// the original flow). The Lark platform is detected during polling via
	// user_info.tenant_brand and only then do we switch accounts hosts.
	// Starting on accounts.larksuite.com produces a QR whose user_code is not
	// accepted by the Lark launcher and shows "link invalid".
	accountsURL := feishu.AccountsBase(types.DomainFeishu)

	initRes, err := postRegistration(ctx, client, accountsURL, url.Values{"action": {"init"}})
	if err != nil {
		return nil, err
	}
	hasSecret := false
	for _, m := range initRes.SupportedAuthMethods {
		if m == "client_secret" {
			hasSecret = true
		}
	}
	if !hasSecret {
		return nil, nil
	}

	begin, err := postRegistration(ctx, client, accountsURL, url.Values{
		"action":            {"begin"},
		"archetype":         {"PersonalAgent"},
		"auth_method":       {"client_secret"},
		"request_user_info": {"open_id"},
	})
	if err != nil {
		return nil, err
	}
	if begin.DeviceCode == "" || begin.VerificationURIComplete == "" {
		return nil, nil
	}

	verification := begin.VerificationURIComplete
	if verification == "" {
		verification = begin.VerificationURI
	}
	sep := "?"
	if strings.Contains(verification, "?") {
		sep = "&"
	}
	qrURL := verification + sep + "from=opencode-lark&tp=opencode-lark"
	if onURL != nil {
		onURL(qrURL)
	}
	// Render a terminal QR code exactly like qrcode-terminal's `small: true`
	// mode. The crucial part is the quiet zone: qrcode-terminal adds a border,
	// while go-qrcode's ToSmallString() does not. Without it phone scanners
	// can misread the URL and report "link expired".
	fmt.Print(renderQrSmall(qrURL))

	interval := begin.Interval
	if interval < 1 {
		interval = 5
	}
	expire := begin.ExpiresIn
	if expire == 0 {
		expire = begin.ExpireIn
	}
	if timeout > 0 && (expire == 0 || timeout < time.Duration(expire)*time.Second) {
		expire = int(timeout / time.Second)
	}
	deadline := time.Now().Add(time.Duration(expire) * time.Second)
	switched := false

	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(interval) * time.Second):
		}
		poll, err := postRegistration(ctx, client, accountsURL, url.Values{
			"action":      {"poll"},
			"device_code": {begin.DeviceCode},
			"tp":          {"ob_app"},
		})
		if err != nil {
			continue
		}
		if poll.UserInfo.TenantBrand == "lark" && !switched {
			switched = true
			accountsURL = feishu.AccountsBase(types.DomainLark)
		}
		if poll.ClientID != "" && poll.ClientSecret != "" {
			// Domain is always determined by the platform's tenant_brand, just
			// like the JS version — never by the user's Step 1 selection.
			resultDomain := types.DomainFeishu
			if poll.UserInfo.TenantBrand == "lark" || switched {
				resultDomain = types.DomainLark
			}
			result := &OnboardResult{
				AppID:     poll.ClientID,
				AppSecret: poll.ClientSecret,
				Domain:    resultDomain,
			}
			// Best effort: fetch the bot name.
			c := feishu.NewClient(result.AppID, result.AppSecret, resultDomain)
			if info, err := c.GetBotInfo(ctx); err == nil {
				result.BotName = info.AppName
			}
			return result, nil
		}
		if poll.Error == "access_denied" || poll.Error == "expired_token" {
			return nil, nil
		}
	}
	return nil, nil
}
