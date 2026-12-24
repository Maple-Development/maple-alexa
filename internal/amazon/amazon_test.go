package amazon

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type pretend struct {
	t        *testing.T
	calls    []string
	bodies   []string
	expired  bool
	revoked  bool
	sessions int
	idle     bool
}

func (p *pretend) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	call := r.Method + " " + r.URL.Host + r.URL.Path
	p.calls = append(p.calls, call)
	p.bodies = append(p.bodies, string(body))
	w := httptest.NewRecorder()
	if strings.HasPrefix(r.URL.Host, "alexa.") && r.URL.Path != "/api/language" {
		if r.Header.Get("Cookie") != fmt.Sprintf("at-main=a%d; csrf=token", p.sessions) || r.Header["csrf"][0] != "token" {
			p.t.Errorf("%s sent cookies %q", call, r.Header.Get("Cookie"))
		}
	}
	switch call {
	case "POST api.amazon.com/auth/register":
		if strings.Contains(string(body), "bad-code") {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"response":{"error":{"code":"InvalidValue","message":"Nope"}}}`)
			break
		}
		fmt.Fprint(w, `{"response":{"success":{"tokens":{"bearer":{"refresh_token":"Atnr|r"}}}}}`)
	case "POST www.amazon.com/ap/exchangetoken/cookies":
		if p.revoked {
			w.WriteHeader(400)
			break
		}
		p.sessions++
		p.expired = false
		fmt.Fprintf(w, `{"response":{"tokens":{"cookies":{".amazon.com":[{"Name":"at-main","Value":"a%d"}]}}}}`, p.sessions)
	case "GET alexa.amazon.com/api/language":
		w.Header().Add("Set-Cookie", `csrf=token; Path=/; Secure`)
		w.WriteHeader(404)
	case "GET alexa.amazon.com/api/endpoints":
		fmt.Fprint(w, `{"websiteApiUrl":"https://alexa.amazon.com"}`)
	default:
		if p.expired {
			w.WriteHeader(401)
			break
		}
		switch r.URL.Path {
		case "/api/devices-v2/device":
			fmt.Fprint(w, `{"devices":[
				{"accountName":"Kitchen","serialNumber":"K","deviceType":"T","deviceOwnerCustomerId":"O","online":true,"capabilities":["AUDIO_PLAYER","MUSIC_SKILL"]},
				{"accountName":"Bedroom","serialNumber":"B","online":false,"capabilities":["MUSIC_SKILL"]},
				{"accountName":"Phone","serialNumber":"P","online":true,"capabilities":["AUDIO_PLAYER"]},
				{"accountName":"Up & Down (stairs)","serialNumber":"G","online":true,"capabilities":["MUSIC_SKILL"],"clusterMembers":["B","K"]},
				{"accountName":"Asleep","serialNumber":"A","online":true,"capabilities":["MUSIC_SKILL"],"clusterMembers":["B"]}]}`)
		case "/api/np/command":
			if p.idle {
				w.WriteHeader(400)
			}
		case "/api/np/player":
			fmt.Fprint(w, `{"playerInfo":{"state":"PLAYING","infoText":{"title":"Night Drive"},"progress":{"mediaLength":226,"mediaProgress":21},"volume":{"volume":40,"muted":false}}}`)
		}
	}
	return w.Result(), nil
}

func setup(t *testing.T) (*Client, *pretend) {
	p := &pretend{t: t}
	return &Client{HTTP: &http.Client{Transport: p}, Login: Login{Refresh: "Atnr|r"}}, p
}

func TestSignIn(t *testing.T) {
	p := &pretend{t: t}
	s := NewSignIn()
	s.HTTP = &http.Client{Transport: p}
	address, err := url.Parse(s.Address())
	if err != nil || address.Host != "www.amazon.com" || address.Path != "/ap/signin" {
		t.Fatalf("address is %s, %v", address, err)
	}
	client, _ := strings.CutPrefix(address.Query().Get("openid.oa2.client_id"), "device:")
	if text, _ := hex.DecodeString(client); string(text) != s.serial+"#A2IVLV5VM2W81" || len(s.serial) != 32 {
		t.Errorf("client is %q", text)
	}
	landed := "https://www.amazon.com/ap/maplanding?openid.mode=id_res&openid.oa2.authorization_code="
	login, err := s.Finish(t.Context(), " "+landed+"good\n")
	if err != nil || login.Refresh != "Atnr|r" || login.Serial != s.serial {
		t.Errorf("login is %+v, %v", login, err)
	}
	var sent struct {
		Auth map[string]string `json:"auth_data"`
	}
	_ = json.Unmarshal([]byte(p.bodies[0]), &sent)
	if sent.Auth["authorization_code"] != "good" || sent.Auth["code_verifier"] != s.verifier || sent.Auth["client_id"] != client {
		t.Errorf("sent %v", sent.Auth)
	}
	for landed, reason := range map[string]string{landed + "bad-code": "Nope", "https://www.amazon.com/": "no sign-in code"} {
		if _, err := s.Finish(t.Context(), landed); err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("got %v, wanted %q", err, reason)
		}
	}
}

func TestFindsEchos(t *testing.T) {
	client, _ := setup(t)
	devices, err := client.Devices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	echos := Echos(devices)
	if len(echos) != 2 || echos["K"][1].Serial != "K" || echos["G"][1].Serial != "K" {
		t.Errorf("found %+v", echos)
	}
}

func TestControlsAnEcho(t *testing.T) {
	client, p := setup(t)
	kitchen := Device{Name: "Kitchen", Serial: "K", Type: "T", Owner: "O"}
	expected := 0
	echo := &Echo{Client: client, Device: kitchen, Skill: "maple music", Expect: func() { expected++ }}
	said := func() map[string]any {
		t.Helper()
		var sent struct {
			Sequence string `json:"sequenceJson"`
		}
		var sequence struct {
			Start struct {
				Type    string
				Payload map[string]any `json:"operationPayload"`
			} `json:"startNode"`
		}
		if err := json.Unmarshal([]byte(p.bodies[len(p.bodies)-1]), &sent); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal([]byte(sent.Sequence), &sequence)
		sequence.Start.Payload["type"] = sequence.Start.Type
		return sequence.Start.Payload
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(echo.Start(t.Context()))
	if got := said(); got["text"] != "ask maple music to play maple mix" || got["deviceSerialNumber"] != "K" || got["customerId"] != "O" || expected != 1 {
		t.Errorf("said %v", got)
	}
	group := &Echo{Client: client, Device: Device{Name: "Up & Down (stairs)", Serial: "G"}, Skill: "maple music"}
	group.SpeakThrough(kitchen)
	check(group.Start(t.Context()))
	if got := said(); got["text"] != "ask maple music to play maple mix on up and down stairs" || got["deviceSerialNumber"] != "K" {
		t.Errorf("said %v", got)
	}
	check(echo.SetVolume(t.Context(), 30))
	if got := p.bodies[len(p.bodies)-1]; !strings.Contains(got, `"VolumeLevelCommand"`) || !strings.Contains(got, `"volumeLevel":30`) {
		t.Errorf("volume sent %s", got)
	}
	p.idle = true
	check(echo.SetVolume(t.Context(), 40))
	if got := said(); got["value"] != 40.0 || got["type"] != "Alexa.DeviceControls.Volume" {
		t.Errorf("an idle Echo got %v", got)
	}
	p.idle = false
	for button, press := range map[string]func(context.Context) error{"Next": echo.Skip, "Pause": echo.Pause, "Play": echo.Resume} {
		check(press(t.Context()))
		if got := p.bodies[len(p.bodies)-1]; !strings.Contains(got, `"`+button+`Command"`) {
			t.Errorf("%s sent %s", button, got)
		}
	}
	state, err := echo.State(t.Context())
	if err != nil || !state.Playing || state.Title != "Night Drive" || state.Paused || state.Position != 21*time.Second || state.Length != 226*time.Second || state.Volume != 40 {
		t.Errorf("state is %+v, %v", state, err)
	}
	if p.sessions != 1 {
		t.Errorf("signed in %d times", p.sessions)
	}
}

func TestRenewsTheSession(t *testing.T) {
	client, p := setup(t)
	if _, err := client.Devices(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.expired = true
	if _, err := client.Devices(t.Context()); err != nil || p.sessions != 2 {
		t.Errorf("renewed %d times, %v", p.sessions, err)
	}
	p.expired, p.revoked = true, true
	if _, err := client.Devices(t.Context()); !errors.Is(err, ErrSignedOut) {
		t.Errorf("got %v", err)
	}
}
