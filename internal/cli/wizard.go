package cli

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/idealisan/opencode-lark-go/internal/config"
	"github.com/idealisan/opencode-lark-go/internal/types"
)

const (
	green = "\x1b[32m"
	red   = "\x1b[31m"
	dim   = "\x1b[2m"
	bold  = "\x1b[1m"
	reset = "\x1b[0m"
)

var stdinReader = bufio.NewReader(os.Stdin)

func out(format string, args ...any) { fmt.Printf(format, args...) }

func ask(prompt string) string {
	out("%s", prompt)
	line, _ := stdinReader.ReadString('\n')
	return strings.TrimSpace(line)
}

func askSecret(prompt string) string {
	if term.IsTerminal(int(syscall.Stdin)) {
		out("%s", prompt)
		b, err := term.ReadPassword(int(syscall.Stdin))
		fmt.Println()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	return ask(prompt)
}

// resolvePlatform mirrors the TypeScript wizard's platform picker.
func resolvePlatform(answer, fallback string) types.FeishuDomain {
	v := strings.ToLower(strings.TrimSpace(answer))
	switch v {
	case "1", "feishu", "飞书":
		return types.DomainFeishu
	case "2", "lark":
		return types.DomainLark
	}
	if fallback == "lark" {
		return types.DomainLark
	}
	return types.DomainFeishu
}

// RunWizard performs the 4-step interactive setup, matching the TS wizard:
// Step 1 platform, Step 2 credentials, Step 3 server, Step 4 save.
func RunWizard(ctx context.Context) error {
	out("\n%s🚀 Welcome to opencode-lark!%s\n\nNo configuration found. Let's set things up.\n\n", bold, reset)

	// ── Step 1/4: Platform ──
	out("%sStep 1/4: Platform%s\n", dim, reset)
	fallback := "feishu"
	if strings.EqualFold(strings.TrimSpace(os.Getenv("FEISHU_DOMAIN")), "lark") ||
		strings.EqualFold(strings.TrimSpace(os.Getenv("FEISHU_DOMAIN")), "international") {
		fallback = "lark"
	}
	def := "1"
	if fallback == "lark" {
		def = "2"
	}
	answer := ask("  Which platform are you connecting to?\n" +
		"  1. Feishu (飞书 · 中国版)\n" +
		"  2. Lark (国际版)\n" +
		fmt.Sprintf("  选择 [%s]: ", def))
	domain := resolvePlatform(answer, fallback)
	out("%s  ✓ Platform: %s%s\n\n", green, domain, reset)

	// ── Step 2/4: Credentials ──
	label := "Feishu"
	if domain == types.DomainLark {
		label = "Lark"
	}
	out("%sStep 2/4: %s Credentials%s\n", dim, label, reset)

	var appID, appSecret string
	if term.IsTerminal(int(syscall.Stdin)) {
		choice := ask("  1. 扫码自动创建应用（推荐）\n  2. 手动输入 App ID / App Secret\n  选择 [1/2]: ")
		if choice == "1" || choice == "" {
			result, err := QrRegister(ctx, domain, func(u string) {
				out("%s  打开链接: %s%s\n", dim, u, reset)
			}, 10*time.Minute)
			if err != nil {
				out("%s  扫码出错: %v%s\n", red, err, reset)
			}
			if result != nil {
				appID, appSecret = result.AppID, result.AppSecret
				domain = result.Domain
				out("%s  ✓ 应用创建成功: %s%s\n\n", green, appID, reset)
			} else {
				out("%s  扫码未完成，回退到手动输入。%s\n", red, reset)
			}
		}
	}

	for appID == "" {
		appID = ask(fmt.Sprintf("  Enter your %s App ID: ", label))
		if appID == "" {
			out("%s  App ID cannot be empty.%s\n", red, reset)
		}
	}
	for appSecret == "" {
		appSecret = askSecret(fmt.Sprintf("  Enter your %s App Secret: ", label))
		if appSecret == "" {
			out("%s  App Secret cannot be empty.%s\n", red, reset)
		}
	}
	out("\n")

	// ── Step 3/4: opencode Server ──
	out("%sStep 3/4: opencode Server%s\n", dim, reset)
	const fallbackURL = "http://localhost:4096"
	serverURL := strings.TrimSpace(os.Getenv("OPENCODE_SERVER_URL"))
	if serverURL != "" {
		out("%s  Using %s (OPENCODE_SERVER_URL)\n%s", dim, serverURL, reset)
	} else {
		input := ask(fmt.Sprintf("  opencode server URL [%s]: ", fallbackURL))
		serverURL = input
		if serverURL == "" {
			serverURL = fallbackURL
		}
	}
	baseURL := strings.ReplaceAll(serverURL, "localhost", "127.0.0.1")
	password := os.Getenv("OPENCODE_SERVER_PASSWORD")
	if password == "" {
		password = askSecret("  Enter opencode server password (OPENCODE_SERVER_PASSWORD): ")
	}

	connected := false
	client := &http.Client{Timeout: 5 * time.Second}
	for !connected {
		req, err := http.NewRequest(http.MethodGet, baseURL+"/api/session/active", nil)
		if err == nil {
			req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("opencode:"+password)))
			resp, err := client.Do(req)
			if err == nil {
				code := resp.StatusCode
				resp.Body.Close()
				if code == 401 {
					out("%s  ✗ Authentication failed (HTTP 401) — wrong OPENCODE_SERVER_PASSWORD%s\n", red, reset)
					password = askSecret("  Re-enter opencode server password: ")
					continue
				}
				if code < 500 {
					connected = true
					out("%s  ✓ Connected to opencode server%s\n\n", green, reset)
					break
				}
			}
		}
		out("%s  ✗ Cannot reach opencode server at %s%s\n\n", red, serverURL, reset)
		out("  Please start it in another terminal:\n")
		out("%s    OPENCODE_SERVER_PASSWORD=... opencode serve --port 4096%s\n\n", dim, reset)
		ask("  Press Enter to retry...")
	}

	// ── Step 4/4: Save ──
	out("%sStep 4/4: Save Configuration%s\n", dim, reset)
	dir := config.ConfigDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	envPath := filepath.Join(dir, ".env."+appID)
	var lines []string
	lines = append(lines,
		"FEISHU_APP_ID="+appID,
		"FEISHU_APP_SECRET="+appSecret,
		"FEISHU_DOMAIN="+string(domain),
	)
	if serverURL != fallbackURL {
		lines = append(lines, "OPENCODE_SERVER_URL="+serverURL)
	}
	if password != "" {
		lines = append(lines,
			"OPENCODE_SERVER_PASSWORD="+password,
			"OPENCODE_SERVER_USERNAME=opencode",
		)
	}
	if err := os.WriteFile(envPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	out("%s  ✓ Configuration saved to %s%s\n", green, envPath, reset)
	return nil
}
