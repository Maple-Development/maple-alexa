package main

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/alexa"
	"github.com/Maple-Development/maple-alexa/internal/skill"
)

type amazonStub struct{ enabled int }

func (a *amazonStub) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/enablement") {
		a.enabled++
	}
	answer := `{"access_token":"a","expires_in":3600,"manifest":{"lastUpdateRequest":{"status":"SUCCEEDED"}}}`
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(answer))}, nil
}

func TestKeepsTheSkillFresh(t *testing.T) {
	file := filepath.Join(t.TempDir(), "skill.json")
	synctest.Test(t, func(t *testing.T) {
		stub := &amazonStub{}
		setup := &skill.Setup{
			File:   file,
			State:  skill.State{SkillID: "s1", Ready: true, Renewed: time.Now()},
			Client: &skill.Client{HTTP: &http.Client{Transport: stub}},
			Wait:   skill.Pause,
		}
		server := alexa.NewServer("https://pi.example", alexa.Secret{Path: "x", Key: make([]byte, 32)}, nil, nil, nil)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { keep(ctx, setup, server); close(done) }()
		check := func(length time.Duration, want int) {
			t.Helper()
			time.Sleep(length)
			synctest.Wait()
			if stub.enabled != want {
				t.Errorf("after %s it refreshed %d times, wanted %d", length, stub.enabled, want)
			}
		}
		check(3*time.Hour, 0)
		check(2*time.Hour, 1)
		check(3*time.Hour, 1)
		check(2*time.Hour, 2)
		cancel()
		<-done
	})
}
