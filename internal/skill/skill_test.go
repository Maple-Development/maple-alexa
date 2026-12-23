package skill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type pretend struct {
	t        *testing.T
	calls    []string
	bodies   map[string]string
	answers  map[string]string
	statuses map[string]int
}

func (p *pretend) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	call := r.Method + " " + r.URL.Path
	w := httptest.NewRecorder()
	switch r.URL.Host {
	case "api.amazon.com":
		form, _ := url.ParseQuery(string(body))
		call = "token " + form.Get("grant_type")
		p.bodies[call] = string(body)
		if p.statuses[call] != 0 {
			w.WriteHeader(p.statuses[call])
			fmt.Fprint(w, `{"error":"invalid_grant","error_description":"Revoked"}`)
			return w.Result(), nil
		}
		fmt.Fprint(w, `{"access_token":"Atza|a","refresh_token":"Atzr|r","expires_in":3600}`)
		return w.Result(), nil
	case "upload.example":
		w.Header().Set("ETag", `"tag"`)
	default:
		if r.Header.Get("Authorization") != "Bearer Atza|a" {
			p.t.Errorf("%s sent %q", call, r.Header.Get("Authorization"))
		}
	}
	p.calls = append(p.calls, call)
	p.bodies[call] = string(body)
	if status := p.statuses[call]; status != 0 {
		w.WriteHeader(status)
	}
	fmt.Fprint(w, p.answers[call])
	return w.Result(), nil
}

const (
	status  = "GET /v1/skills/s1/status"
	upload  = "GET /v0/catalogs/c1/uploads/u1"
	content = "PUT /v1/skills/s1/stages/development/manifest"
	enable  = "PUT /v1/skills/s1/stages/development/enablement"
	disable = "DELETE /v1/skills/s1/stages/development/enablement"
)

func newSetup(t *testing.T) (*Setup, *pretend) {
	p := &pretend{t: t, bodies: map[string]string{}, statuses: map[string]int{}, answers: map[string]string{
		"GET /v1/vendors":              `{"vendors":[{"id":"v1","name":"Me"}]}`,
		"POST /v1/skills":              `{"skillId":"s1"}`,
		status:                         `{"manifest":{"lastUpdateRequest":{"status":"SUCCEEDED"}}}`,
		"POST /v0/catalogs":            `{"id":"c1"}`,
		"POST /v0/catalogs/c1/uploads": `{"id":"u1","presignedUploadParts":[{"url":"https://upload.example/part","partNumber":1}]}`,
		upload:                         `{"status":"IN_PROGRESS","ingestionSteps":[{"name":"SLU_MODELING","status":"PENDING"},{"name":"ER_INGESTION","status":"SUCCEEDED"}]}`,
	}}
	return &Setup{
		File:     filepath.Join(t.TempDir(), "skill.json"),
		State:    State{Alias: "maple music", Public: "https://pi.example"},
		Client:   &Client{HTTP: &http.Client{Transport: p}, Access: Access{ClientID: "id", ClientSecret: "secret", Refresh: "Atzr|r"}},
		Endpoint: "https://pi.example/music/private",
		Say:      func(string) {},
		Wait:     func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	}, p
}

func TestSetsUpOnceThenOnlyRefreshes(t *testing.T) {
	s, p := newSetup(t)
	if err := s.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /v1/vendors", "POST /v1/skills", status, "GET /v1/vendors", "POST /v0/catalogs", "PUT /v0/skills/s1/catalogs/c1",
		"POST /v0/catalogs/c1/uploads", "PUT /part", "POST /v0/catalogs/c1/uploads/u1", upload, content, status, disable, enable,
	}
	if !slices.Equal(p.calls, want) {
		t.Errorf("called\n%s", strings.Join(p.calls, "\n"))
	}
	if !strings.Contains(p.bodies["POST /v0/catalogs"], "AlexaMusic.Catalog.MusicPlaylist") || !strings.Contains(p.bodies["POST /v0/catalogs/c1/uploads/u1"], `\"tag\"`) {
		t.Errorf("sent %v", p.bodies)
	}
	saved, err := Load(s.File)
	if err != nil || saved.SkillID != "s1" || saved.Catalog != "c1" || !saved.Ready || saved.Renewed.IsZero() {
		t.Errorf("saved %+v, %v", saved, err)
	}
	p.calls = nil
	p.statuses[disable] = 404
	if err := s.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"GET /v1/skills/s1/stages/development/manifest", content, status, disable, enable}; !slices.Equal(p.calls, want) {
		t.Errorf("then called\n%s", strings.Join(p.calls, "\n"))
	}
}

func TestCarriesOnAfterProblems(t *testing.T) {
	s, p := newSetup(t)
	p.statuses["PUT /part"] = 500
	if err := s.Run(t.Context()); err == nil || s.State.Catalog != "c1" {
		t.Fatalf("got %v with %+v", err, s.State)
	}
	delete(p.statuses, "PUT /part")
	p.calls = nil
	good := p.answers[upload]
	p.answers[upload] = `{"ingestionSteps":[{"name":"ER_INGESTION","status":"FAILED"}]}`
	if err := s.Run(t.Context()); err == nil || s.State.Uploaded != "" || slices.Contains(p.calls, "POST /v1/skills") {
		t.Errorf("got %v with %+v after %v", err, s.State, p.calls)
	}
	p.answers[upload] = `{"ingestionSteps":[{"name":"ER_INGESTION","status":"PENDING"}]}`
	if err := s.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "still working") || s.State.Uploaded != "u1" {
		t.Errorf("got %v with %+v", err, s.State)
	}
	p.answers[upload] = good
	if err := s.Run(t.Context()); err != nil || !s.State.Ready {
		t.Errorf("got %v with %+v", err, s.State)
	}
	p.statuses["GET /v1/skills/s1/stages/development/manifest"] = 404
	p.calls = nil
	if err := s.Run(t.Context()); err != nil || !slices.Contains(p.calls, "POST /v1/skills") || slices.Contains(p.calls, "POST /v0/catalogs") {
		t.Errorf("a deleted skill gave %v after %v", err, p.calls)
	}
}

func TestExplainsProblems(t *testing.T) {
	s, p := newSetup(t)
	p.answers[status] = `{"manifest":{"lastUpdateRequest":{"status":"FAILED","errors":[{"message":"Bad icon"}]}}}`
	if err := s.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "Bad icon") {
		t.Errorf("got %v", err)
	}
	s, p = newSetup(t)
	p.answers["GET /v1/vendors"] = `{"vendors":[]}`
	if err := s.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "developer") {
		t.Errorf("got %v", err)
	}
	s, p = newSetup(t)
	p.statuses["POST /v1/skills"], p.answers["POST /v1/skills"] = 400, `{"message":"Invalid","violations":[{"message":"Name is taken"}]}`
	if err := s.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "Name is taken") {
		t.Errorf("got %v", err)
	}
	s, p = newSetup(t)
	p.statuses["token refresh_token"] = 400
	if err := s.Run(t.Context()); !errors.Is(err, ErrSignedOut) {
		t.Errorf("got %v", err)
	}
}

func TestConsent(t *testing.T) {
	_, p := newSetup(t)
	client := &http.Client{Transport: p}
	c := NewConsent(" id ", "secret\n", "https://pi.example/setup/amazon")
	address, err := url.Parse(c.Address())
	if err != nil || address.Host != "www.amazon.com" || address.Query().Get("client_id") != "id" || strings.Contains(c.Address(), "secret") {
		t.Errorf("address is %s, %v", address, err)
	}
	state := address.Query().Get("state")
	access, err := c.Finish(t.Context(), client, url.Values{"state": {state}, "code": {"good"}})
	if err != nil || access.Refresh != "Atzr|r" || access.ClientSecret != "secret" {
		t.Errorf("got %+v, %v", access, err)
	}
	if sent, _ := url.ParseQuery(p.bodies["token authorization_code"]); sent.Get("code") != "good" || len(sent.Get("code_verifier")) < 43 {
		t.Errorf("sent %v", sent)
	}
	for _, bad := range []url.Values{{"state": {"other"}, "code": {"good"}}, {"state": {state}, "error": {"access_denied"}}} {
		if _, err := c.Finish(t.Context(), client, bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

func TestCatalogNames(t *testing.T) {
	data, err := catalog(time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC))
	if err != nil || !strings.Contains(string(data), `"version":2.0`) {
		t.Fatalf("%s, %v", data, err)
	}
	var sent struct {
		Entities []struct {
			ID      string
			Names   []struct{ Value string }
			Updated string `json:"lastUpdatedTime"`
		}
	}
	if err := json.Unmarshal(data, &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.Entities) != Speakers+1 || sent.Entities[0].Names[0].Value != "my queue" || sent.Entities[20].ID != "playlist.maple-20" ||
		sent.Entities[20].Names[0].Value != "queue twenty" || sent.Entities[0].Updated != "2026-12-23T00:00:00.000Z" {
		t.Errorf("sent %+v", sent.Entities)
	}
}
