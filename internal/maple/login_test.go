package maple

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLinksOnceThenRefreshes(t *testing.T) {
	polls, refreshes, links := 0, 0, 0
	refused := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("client_id") != "app" {
			t.Errorf("wrong client: %v", r.Form)
		}
		switch {
		case r.URL.Path == "/api/auth/device/code":
			links++
			if r.FormValue("scope") != Scope {
				t.Errorf("asked for %q", r.FormValue("scope"))
			}
			fmt.Fprint(w, `{"device_code":"d","user_code":"KTPX4M7Q","verification_uri_complete":"https://x/link","interval":1}`)
		case r.FormValue("grant_type") == "refresh_token":
			refreshes++
			if refused {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"error":"invalid_grant"}`)
				return
			}
			if want := fmt.Sprint("r", refreshes-1); r.FormValue("refresh_token") != want {
				t.Errorf("used %s, wanted %s", r.FormValue("refresh_token"), want)
			}
			fmt.Fprintf(w, `{"access_token":"a%d","refresh_token":"r%d","expires_in":3600}`, refreshes, refreshes)
		default:
			if polls++; polls == 1 {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"error":"authorization_pending"}`)
				return
			}
			fmt.Fprint(w, `{"access_token":"a0","refresh_token":"r0","expires_in":3600}`)
		}
	}))
	defer server.Close()
	file := filepath.Join(t.TempDir(), "data", "login.json")
	var shown string
	open := func() *Login {
		return &Login{API: server.URL, ClientID: "app", File: file, Show: func(code, _ string) { shown = code }}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	check := func(login *Login, renew bool, want string) {
		t.Helper()
		if got, err := login.Token(ctx, renew); got != want || err != nil {
			t.Fatalf("got %q, %v, wanted %q", got, err, want)
		}
	}
	login := open()
	check(login, false, "a0")
	check(login, false, "a0")
	check(login, true, "a1")
	if shown != "KTPX4M7Q" || links != 1 {
		t.Errorf("showed %q, linked %d times", shown, links)
	}
	login = open()
	check(login, false, "a1")
	check(login, true, "a2")
	refused = true
	check(login, true, "a0")
	if links != 2 {
		t.Errorf("linked %d times", links)
	}
	if left, _ := os.ReadDir(filepath.Dir(file)); len(left) != 1 {
		t.Errorf("left %d files", len(left))
	}
}

func TestKeepsTheLoginWhenMapleIsDown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(502) }))
	defer server.Close()
	file := filepath.Join(t.TempDir(), "login.json")
	saved := `{"access":"old","refresh":"r","expires":"2020-01-01T00:00:00Z"}`
	_ = os.WriteFile(file, []byte(saved), 0o600)
	login := &Login{API: server.URL, ClientID: "app", File: file, Show: func(string, string) { t.Error("tried to link again") }}
	if token, err := login.Token(context.Background(), false); err == nil {
		t.Errorf("got %q", token)
	}
	if data, _ := os.ReadFile(file); string(data) != saved {
		t.Errorf("changed the login: %s", data)
	}
}

func TestScopeAndMissingScopeMessage(t *testing.T) {
	if !strings.Contains(Scope, "listening:write") {
		t.Fatalf("Scope %q does not ask for listening:write", Scope)
	}
	var refreshedWithoutScope bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/device/code":
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_scope","error_description":"invalid scope"}`)
		case "/api/auth/oauth2/token":
			if r.FormValue("grant_type") == "refresh_token" {
				refreshedWithoutScope = r.FormValue("scope") == ""
				fmt.Fprint(w, `{"access_token":"a1","refresh_token":"r1","expires_in":3600}`)
			}
		}
	}))
	defer server.Close()

	file := filepath.Join(t.TempDir(), "old-login.json")
	_ = os.WriteFile(file, []byte(`{"access":"a0","refresh":"r0","expires":"2020-01-01T00:00:00Z"}`), 0o600)
	old := &Login{API: server.URL, ClientID: "app", File: file, Show: func(string, string) { t.Error("unexpected relink") }}
	token, err := old.Token(context.Background(), false)
	if err != nil || token != "a1" || !refreshedWithoutScope {
		t.Fatalf("refresh failed: token=%q err=%v noScope=%v", token, err, refreshedWithoutScope)
	}

	fresh := &Login{API: server.URL, ClientID: "app", File: filepath.Join(t.TempDir(), "new.json"), Show: func(string, string) {}}
	_, err = fresh.Token(context.Background(), false)
	if err == nil || !strings.Contains(err.Error(), "listening:write") || !strings.Contains(err.Error(), "https://play.maple.music/developers") {
		t.Fatalf("expected actionable error for invalid_scope, got %v", err)
	}
}
