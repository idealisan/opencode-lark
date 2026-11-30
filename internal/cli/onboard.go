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

// QrRegister runs the device-code flow: init -> begin -> render QR -> poll.
// onURL is called with the verification URL so the wizard can display it.
func QrRegister(ctx context.Context, domain types.FeishuDomain, onURL func(string), timeout time.Duration) (*OnboardResult, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	accountsURL := feishu.AccountsBase(domain)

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
	// Render a real terminal QR code.
	if q, err := qrcode.New(qrURL, qrcode.Low); err == nil {
		fmt.Println(q.ToSmallString(false))
	}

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
			resultDomain := domain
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
