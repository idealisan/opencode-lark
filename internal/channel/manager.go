// Package channel discovers and selects configured Feishu accounts.
package channel

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/idealisan/opencode-lark-go/internal/config"
)

type Account struct {
	AppID    string
	FilePath string
}

type Manager struct {
	dir string
}

func New() *Manager { return &Manager{dir: config.ConfigDir()} }

// List returns all .env.<appId> accounts sorted by app id.
func (m *Manager) List() []Account {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return nil
	}
	var out []Account
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".env.") && len(name) > 5 {
			out = append(out, Account{AppID: name[5:], FilePath: filepath.Join(m.dir, name)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AppID < out[j].AppID })
	return out
}

// Pick selects an account. With one account it auto-selects; with multiple it
// prompts interactively. Returns nil when there are none.
func (m *Manager) Pick() *Account {
	accounts := m.List()
	if len(accounts) == 0 {
		return nil
	}
	if len(accounts) == 1 {
		fmt.Printf("Auto-selecting config: %s\n", accounts[0].AppID)
		return &accounts[0]
	}
	fmt.Println("\nAvailable configurations:")
	for i, a := range accounts {
		fmt.Printf("  %d. %s\n", i+1, a.AppID)
	}
	fmt.Printf("Select [1]: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	idx := 0
	if v := strings.TrimSpace(line); v != "" {
		n, err := strconv.Atoi(v)
		if err == nil && n >= 1 && n <= len(accounts) {
			idx = n - 1
		}
	}
	return &accounts[idx]
}
