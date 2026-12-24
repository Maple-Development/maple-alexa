package amazon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	pageAgent    = "AppleWebKit PitanguiBridge/2.2.595606.0-[HARDWARE=iPhone14_7][SOFTWARE=17.4.1][DEVICE=iPhone] MapleAlexa/1"
	sessionFor   = 24 * time.Hour
	musicSkills  = "MUSIC_SKILL"
	previewStart = "com.amazon.alexa.behaviors.model."
)

var ErrSignedOut = errors.New("Amazon needs you to sign in again")

type Client struct {
	HTTP  *http.Client
	Login Login

	mu      sync.Mutex
	cookies map[string]string
	base    string
	since   time.Time
}

type Device struct {
	Name         string   `json:"accountName"`
	Serial       string   `json:"serialNumber"`
	Type         string   `json:"deviceType"`
	Family       string   `json:"deviceFamily"`
	Owner        string   `json:"deviceOwnerCustomerId"`
	Online       bool     `json:"online"`
	Capabilities []string `json:"capabilities"`
	Members      []string `json:"clusterMembers"`
}

func (d Device) PlaysMusicSkills() bool {
	return slices.Contains(d.Capabilities, musicSkills)
}

type session struct {
	base    string
	cookies map[string]string
}

func (c *Client) session(ctx context.Context, renew bool) (session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !renew && c.cookies != nil && time.Since(c.since) < sessionFor {
		return session{c.base, c.cookies}, nil
	}
	site := cmp.Or(c.Login.Site, home)
	cookies, err := c.exchange(ctx, site)
	if err != nil {
		return session{}, err
	}
	base := "https://alexa." + site
	if err := c.findCSRF(ctx, base, cookies); err != nil {
		return session{}, err
	}
	c.base, c.cookies, c.since = base, cookies, time.Now()
	var endpoints struct {
		Website string `json:"websiteApiUrl"`
	}
	if c.ask(ctx, session{base, cookies}, http.MethodGet, "/api/endpoints", nil, &endpoints) == nil {
		if address, err := url.Parse(endpoints.Website); err == nil && address.Scheme == "https" && strings.HasPrefix(address.Host, "alexa.amazon.") {
			c.base = "https://" + address.Host
		}
	}
	return session{c.base, c.cookies}, nil
}

func (c *Client) exchange(ctx context.Context, site string) (map[string]string, error) {
	form := url.Values{
		"app_name":             {appName},
		"app_version":          {appVersion},
		"di.hw.version":        {"iPhone"},
		"di.os.name":           {"iOS"},
		"di.os.version":        {"16.6"},
		"di.sdk.version":       {"6.12.4"},
		"domain":               {"." + site},
		"requested_token_type": {"auth_cookies"},
		"source_token":         {c.Login.Refresh},
		"source_token_type":    {"refresh_token"},
	}
	var answer struct {
		Response struct {
			Tokens struct {
				Cookies map[string][]struct{ Name, Value string } `json:"cookies"`
			} `json:"tokens"`
		} `json:"response"`
	}
	header := http.Header{
		"Content-Type":                {"application/x-www-form-urlencoded"},
		"X-Amzn-Identity-Auth-Domain": {"api." + site},
	}
	_, err := call(ctx, c.HTTP, http.MethodPost, "https://www."+site+"/ap/exchangetoken/cookies", header, []byte(form.Encode()), &answer)
	var status statusError
	if errors.As(err, &status) && (status == http.StatusBadRequest || status == http.StatusUnauthorized || status == http.StatusForbidden) {
		return nil, ErrSignedOut
	}
	if err != nil {
		return nil, err
	}
	cookies := map[string]string{}
	for _, cookie := range answer.Response.Tokens.Cookies["."+site] {
		cookies[cookie.Name] = cookie.Value
	}
	if len(cookies) == 0 {
		return nil, ErrSignedOut
	}
	return cookies, nil
}

func (c *Client) findCSRF(ctx context.Context, base string, cookies map[string]string) error {
	var last error
	for _, path := range []string{"/api/language", "/spa/index.html", "/api/devices-v2/device?cached=false", "/api/strings"} {
		header, err := call(ctx, c.HTTP, http.MethodGet, base+path, headers(session{base, cookies}), nil, nil)
		for _, line := range header.Values("Set-Cookie") {
			pair, _, _ := strings.Cut(line, ";")
			if name, value, ok := strings.Cut(pair, "="); ok {
				cookies[strings.TrimSpace(name)] = value
			}
		}
		if cookies["csrf"] != "" {
			return nil
		}
		last = err
	}
	return cmp.Or(last, errors.New("Amazon didn't finish signing in"))
}

func headers(s session) http.Header {
	var line []string
	for name, value := range s.cookies {
		line = append(line, name+"="+value)
	}
	slices.Sort(line)
	header := http.Header{
		"Content-Type": {"application/json; charset=utf-8"},
		"Cookie":       {strings.Join(line, "; ")},
		"Origin":       {s.base},
		"Referer":      {s.base + "/spa/index.html"},
		"User-Agent":   {pageAgent},
	}
	if token := s.cookies["csrf"]; token != "" {
		header["csrf"] = []string{token}
	}
	return header
}

func (c *Client) ask(ctx context.Context, s session, method, path string, body, answer any) error {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}
	_, err := call(ctx, c.HTTP, method, s.base+path, headers(s), data, answer)
	return err
}

func (c *Client) do(ctx context.Context, method, path string, body, answer any) error {
	s, err := c.session(ctx, false)
	if err != nil {
		return err
	}
	err = c.ask(ctx, s, method, path, body, answer)
	var status statusError
	if errors.As(err, &status) && (status == http.StatusUnauthorized || status == http.StatusForbidden) {
		if s, err = c.session(ctx, true); err != nil {
			return err
		}
		err = c.ask(ctx, s, method, path, body, answer)
	}
	return err
}

func (c *Client) Devices(ctx context.Context) ([]Device, error) {
	var answer struct {
		Devices []Device `json:"devices"`
	}
	err := c.do(ctx, http.MethodGet, "/api/devices-v2/device?cached=true", nil, &answer)
	return answer.Devices, err
}

func (c *Client) run(ctx context.Context, device Device, kind, skill string, extra map[string]any) error {
	payload := map[string]any{
		"deviceType":         device.Type,
		"deviceSerialNumber": device.Serial,
		"customerId":         device.Owner,
		"locale":             "en-US",
	}
	for name, value := range extra {
		payload[name] = value
	}
	sequence, err := json.Marshal(map[string]any{
		"@type": previewStart + "Sequence",
		"startNode": map[string]any{
			"@type":            previewStart + "OpaquePayloadOperationNode",
			"type":             kind,
			"skillId":          skill,
			"operationPayload": payload,
		},
	})
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, "/api/behaviors/preview", map[string]string{
		"behaviorId":   "PREVIEW",
		"sequenceJson": string(sequence),
		"status":       "ENABLED",
	}, nil)
}

func busy(err error) bool {
	var status statusError
	return errors.As(err, &status) && status == http.StatusTooManyRequests
}

func (c *Client) Say(ctx context.Context, device Device, text string) error {
	for wait := 2 * time.Second; ; wait *= 2 {
		err := c.run(ctx, device, "Alexa.TextCommand", "amzn1.ask.1p.tellalexa", map[string]any{"text": strings.ToLower(text)})
		if !busy(err) || wait > 4*time.Second {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
	}
}

func (c *Client) SetVolume(ctx context.Context, device Device, volume int) error {
	err := c.do(ctx, http.MethodPost, "/api/np/command?"+device.query(), map[string]any{
		"type":                 "VolumeLevelCommand",
		"volumeLevel":          volume,
		"contentFocusClientId": nil,
	}, nil)
	if busy(err) || err == nil {
		return err
	}
	return c.run(ctx, device, "Alexa.DeviceControls.Volume", "amzn1.ask.1p.alexadevicecontrols", map[string]any{"value": volume})
}

func (c *Client) Press(ctx context.Context, device Device, button string) error {
	return c.do(ctx, http.MethodPost, "/api/np/command?"+device.query(), map[string]any{
		"type":                 button + "Command",
		"contentFocusClientId": nil,
	}, nil)
}

func (d Device) query() string {
	return url.Values{"deviceSerialNumber": {d.Serial}, "deviceType": {d.Type}}.Encode()
}

type Playing struct {
	State string `json:"state"`
	Info  struct {
		Title string `json:"title"`
	} `json:"infoText"`
	Progress struct {
		At     float64 `json:"mediaProgress"`
		Length float64 `json:"mediaLength"`
	} `json:"progress"`
	Volume *struct {
		Volume int  `json:"volume"`
		Muted  bool `json:"muted"`
	} `json:"volume"`
}

func (c *Client) Playing(ctx context.Context, device Device) (Playing, error) {
	var answer struct {
		Player Playing `json:"playerInfo"`
	}
	err := c.do(ctx, http.MethodGet, "/api/np/player?"+device.query()+"&screenWidth=1392", nil, &answer)
	return answer.Player, err
}
