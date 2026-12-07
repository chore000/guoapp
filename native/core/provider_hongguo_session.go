package core

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// 会话 Cookie：注册与取流响应里的 Set-Cookie 之前被直接丢弃，每次请求都是「裸签名」。
// 真实客户端会带着服务端下发的会话态（如 install_id / store-region）反复请求，
// 这里把收到的 Cookie 落盘并按域名回放；服务端不下发时就是空集合，行为与之前一致。

const (
	hongguoSessionFile   = "hongguo-session.json"
	hongguoSessionMax    = 32
	hongguoSessionMaxAge = 180 * 24 * time.Hour
)

type hongguoSessionCookie struct {
	Name     string `json:"name"`
	Value    string `json:"value"`
	Domain   string `json:"domain"`
	Path     string `json:"path,omitempty"`
	HostOnly bool   `json:"hostOnly,omitempty"`
	Expires  int64  `json:"expires,omitempty"`
}

type hongguoSessionJar struct {
	mu      sync.Mutex
	dir     string
	entries map[string]hongguoSessionCookie
	loaded  bool
}

var hongguoSession hongguoSessionJar

func (jar *hongguoSessionJar) setDirectory(directory string) {
	jar.mu.Lock()
	defer jar.mu.Unlock()
	if jar.dir == directory {
		return
	}
	jar.dir = directory
	jar.loaded = false
	jar.entries = nil
}

func (jar *hongguoSessionJar) path() string {
	if jar.dir == "" {
		return ""
	}
	return filepath.Join(jar.dir, hongguoSessionFile)
}

func (jar *hongguoSessionJar) loadLocked() {
	if jar.loaded {
		return
	}
	jar.loaded = true
	jar.entries = map[string]hongguoSessionCookie{}
	path := jar.path()
	if path == "" {
		return
	}
	content, err := os.ReadFile(path)
	if err != nil || len(content) == 0 || len(content) > 64<<10 {
		return
	}
	var stored []hongguoSessionCookie
	if json.Unmarshal(content, &stored) != nil {
		return
	}
	for _, cookie := range stored {
		if cookie.Name == "" || !isHongguoAPIHost(strings.TrimPrefix(cookie.Domain, ".")) {
			continue
		}
		jar.entries[sessionCookieKey(cookie)] = cookie
	}
}

func sessionCookieKey(cookie hongguoSessionCookie) string {
	return cookie.Name + "|" + cookie.Domain + "|" + cookie.Path
}

func (jar *hongguoSessionJar) saveLocked() {
	path := jar.path()
	if path == "" {
		return
	}
	entries := make([]hongguoSessionCookie, 0, len(jar.entries))
	for _, cookie := range jar.entries {
		entries = append(entries, cookie)
	}
	sort.Slice(entries, func(i, j int) bool { return sessionCookieKey(entries[i]) < sessionCookieKey(entries[j]) })
	encoded, err := json.Marshal(entries)
	if err != nil {
		return
	}
	_ = os.WriteFile(path, encoded, 0o600)
}

// applyHongguoSession 把未过期的会话 Cookie 拼进请求头。
func (jar *hongguoSessionJar) apply(request *http.Request) {
	if request == nil || request.URL == nil {
		return
	}
	host := strings.ToLower(request.URL.Hostname())
	if !isHongguoAPIHost(host) {
		return
	}
	jar.mu.Lock()
	defer jar.mu.Unlock()
	jar.loadLocked()
	if len(jar.entries) == 0 {
		return
	}
	now := time.Now()
	pairs := make([]string, 0, len(jar.entries))
	expired := false
	for key, cookie := range jar.entries {
		if cookie.Expires > 0 && now.Unix() > cookie.Expires {
			delete(jar.entries, key)
			expired = true
			continue
		}
		if !sessionCookieMatches(cookie, host, request.URL.Path) {
			continue
		}
		pairs = append(pairs, cookie.Name+"="+cookie.Value)
	}
	if expired {
		jar.saveLocked()
	}
	if len(pairs) == 0 {
		return
	}
	sort.Strings(pairs)
	existing := strings.TrimSpace(request.Header.Get("Cookie"))
	if existing == "" {
		request.Header.Set("Cookie", strings.Join(pairs, "; "))
		return
	}
	request.Header.Set("Cookie", existing+"; "+strings.Join(pairs, "; "))
}

func sessionCookieMatches(cookie hongguoSessionCookie, host, path string) bool {
	domain := strings.ToLower(strings.TrimPrefix(cookie.Domain, "."))
	switch {
	case domain == "":
		return false
	case cookie.HostOnly:
		if host != domain {
			return false
		}
	case host != domain && !strings.HasSuffix(host, "."+domain):
		return false
	}
	if cookie.Path != "" && !strings.HasPrefix(path, cookie.Path) {
		return false
	}
	return true
}

// absorbHongguoSession 收下响应里的 Set-Cookie，下次请求自动带上。
func (jar *hongguoSessionJar) absorb(response *http.Response) {
	if response == nil || response.Request == nil || response.Request.URL == nil {
		return
	}
	host := strings.ToLower(response.Request.URL.Hostname())
	if !isHongguoAPIHost(host) {
		return
	}
	cookies := response.Cookies()
	if len(cookies) == 0 {
		return
	}
	jar.mu.Lock()
	defer jar.mu.Unlock()
	jar.loadLocked()
	changed := false
	for _, cookie := range cookies {
		if cookie.Name == "" {
			continue
		}
		key := sessionCookieKey(hongguoSessionCookie{Name: cookie.Name, Domain: cookie.Domain, Path: cookie.Path})
		// MaxAge < 0 或已过期：服务端在下发删除指令。
		if cookie.MaxAge < 0 || (!cookie.Expires.IsZero() && cookie.Expires.Before(time.Now())) {
			if _, exists := jar.entries[key]; exists {
				delete(jar.entries, key)
				changed = true
			}
			continue
		}
		domain := strings.ToLower(cookie.Domain)
		hostOnly := false
		if domain == "" {
			domain, hostOnly = host, true
		}
		expires := int64(0)
		if !cookie.Expires.IsZero() {
			expires = cookie.Expires.Unix()
			if time.Until(cookie.Expires) > hongguoSessionMaxAge {
				expires = time.Now().Add(hongguoSessionMaxAge).Unix()
			}
		}
		entry := hongguoSessionCookie{
			Name: cookie.Name, Value: cookie.Value, Domain: domain,
			Path: cookie.Path, HostOnly: hostOnly, Expires: expires,
		}
		if previous, exists := jar.entries[sessionCookieKey(entry)]; exists && previous == entry {
			continue
		}
		jar.entries[sessionCookieKey(entry)] = entry
		changed = true
	}
	if !changed {
		return
	}
	if len(jar.entries) > hongguoSessionMax {
		for key := range jar.entries {
			delete(jar.entries, key)
			if len(jar.entries) <= hongguoSessionMax {
				break
			}
		}
	}
	jar.saveLocked()
}

// hongguoCookieNames 返回当前持有的 Cookie 名称，供诊断日志说明会话态是否生效。
func hongguoCookieNames() []string {
	hongguoSession.mu.Lock()
	defer hongguoSession.mu.Unlock()
	hongguoSession.loadLocked()
	names := make([]string, 0, len(hongguoSession.entries))
	for _, cookie := range hongguoSession.entries {
		names = append(names, cookie.Name)
	}
	sort.Strings(names)
	return names
}
