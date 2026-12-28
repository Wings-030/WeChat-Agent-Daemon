package webui

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"wechat-agent-daemon/internal/config"
)

func TestNativeDiscoverAndLoginBeforeEnable(t *testing.T) {
	var signedIn, empty atomic.Bool
	var logins atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-native" {
			t.Error("missing authorization")
		}
		switch r.URL.Path {
		case "/v1/accounts":
			if r.Method == "POST" {
				empty.Store(false)
				io.WriteString(w, `{"id":"one"}`)
			} else if empty.Load() {
				io.WriteString(w, `{"items":[]}`)
			} else if signedIn.Load() {
				io.WriteString(w, `{"items":[{"id":"two"},{"id":"one","authenticated":true,"connection":"online","ownUsername":"private-name"}]}`)
			} else {
				io.WriteString(w, `{"items":[{"id":"one"},{"id":"two"}]}`)
			}
		case "/v1/accounts/one/auth/login":
			logins.Add(1)
			var req struct{ ForceQR, AllowQR bool }
			if json.NewDecoder(r.Body).Decode(&req) != nil || !req.ForceQR || !req.AllowQR {
				t.Error("wrong login strategy")
			}
			io.WriteString(w, `{"id":"op","state":"queued"}`)
		case "/v1/accounts/one/account-operations/op":
			if signedIn.Load() {
				io.WriteString(w, `{"status":"succeeded"}`)
			} else {
				io.WriteString(w, `{"state":"awaiting_scan"}`)
			}
		case "/v1/accounts/one/account-operations/op/qr":
			io.WriteString(w, "png")
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	}))
	defer up.Close()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("channels:\n  native:\n    base_url: "+up.URL+"\n    token: test-native\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mgr, err := config.NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(Options{ConfigManager: mgr})
	call := func(handler http.HandlerFunc, method, path, body string, code int, want string) {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.com/api/channels/native/"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.com")
		r.Header.Set("X-Wxagd-Action", "admin")
		w := httptest.NewRecorder()
		handler(w, r)
		out := w.Body.String()
		if w.Code != code || !strings.Contains(out, want) || strings.Contains(out, "test-native") || strings.Contains(out, "private-name") {
			t.Fatal(w.Code, out)
		}
	}
	signedIn.Store(true)
	call(s.handleNativeAccount, "GET", "account", "", 200, `"selected":"one"`)
	call(s.handleNativeQRStart, "POST", "qr?account=one", "", 200, "succeeded")
	if logins.Load() != 0 {
		t.Fatal("reauthenticated online account")
	}
	signedIn.Store(false)
	call(s.handleNativeAccount, "GET", "account", "", 200, `"selected":""`)
	call(s.handleNativeQRStart, "POST", "qr", "", 409, "请刷新")
	call(s.handleNativeQRStart, "POST", "qr?account=one", "", 200, "queued")
	call(s.handleNativeQRPoll, "GET", "qr/op?account=one", "", 200, `"qrPngBase64":"cG5n"`)
	empty.Store(true)
	call(s.handleNativeQRStart, "POST", "qr?create=1", "", 200, "queued")
	call(s.handleNativeQRPoll, "GET", "qr/op?account=one", "", 200, `"qrPngBase64":"cG5n"`)
	signedIn.Store(true)
	call(s.handleNativeQRPoll, "GET", "qr/op?account=one", "", 200, "succeeded")
	if mgr.Get().Channels.Native.Enabled || logins.Load() != 2 {
		t.Fatal("login must not start replies")
	}
	call(s.handleNativeToggle, "POST", "toggle", `{"account":"one","enabled":true}`, 200, "true")
	saved, err := config.Load(path)
	if err != nil || !saved.Channels.Native.Enabled || saved.Channels.Native.AccountID != "one" {
		t.Fatal("binding not saved", err)
	}
	call(s.handleNativeQRPoll, "GET", "qr/op?account=two", "", 409, "切换")
	call(s.handleNativeToggle, "POST", "toggle", `{"account":"one","enabled":false}`, 200, "false")
}
