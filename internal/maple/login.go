package maple

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const Scope = "offline_access listening:write connect:device transfer:receive transfer:automatic"

type PersonalToken string

func (t PersonalToken) Token(context.Context, bool) (string, error) {
	return string(t), nil
}

type Login struct {
	API      string
	ClientID string
	File     string
	Show     func(code, link string)

	mu    sync.Mutex
	saved *tokens
}

type tokens struct {
	Access  string    `json:"access"`
	Refresh string    `json:"refresh"`
	Expires time.Time `json:"expires"`
}

type tokenReply struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Error        string `json:"error"`
	Description  string `json:"error_description"`
}

func (l *Login) Token(ctx context.Context, renew bool) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.saved == nil {
		saved, err := l.load()
		if err != nil {
			return "", err
		}
		l.saved = saved
	}
	if l.saved == nil {
		return l.link(ctx)
	}
	if !renew && time.Until(l.saved.Expires) > time.Minute {
		return l.saved.Access, nil
	}
	reply, err := l.ask(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {l.saved.Refresh}})
	if err != nil {
		return "", err
	}
	if reply.Error == "invalid_grant" {
		return l.link(ctx)
	}
	return l.keep(reply)
}

func (l *Login) link(ctx context.Context) (string, error) {
	for {
		var code struct {
			DeviceCode  string `json:"device_code"`
			UserCode    string `json:"user_code"`
			Link        string `json:"verification_uri_complete"`
			Interval    int    `json:"interval"`
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		if err := l.post(ctx, "/device/code", url.Values{"scope": {Scope}}, &code); err != nil {
			return "", err
		}
		if code.DeviceCode == "" {
			if code.Error == "invalid_scope" {
				return "", errors.New("Maple refused to link because this app is missing a permission: turn on listening:write, connect:device, transfer:receive and transfer:automatic at https://play.maple.music/developers")
			}
			reason := code.Description
			if reason == "" {
				reason = code.Error
			}
			return "", fmt.Errorf("Maple refused to link: %s", reason)
		}
		l.Show(code.UserCode, code.Link)
		token, err := l.poll(ctx, code.DeviceCode, time.Duration(max(code.Interval, 1))*time.Second)
		if err != nil || token != "" {
			return token, err
		}
	}
}

func (l *Login) poll(ctx context.Context, device string, wait time.Duration) (string, error) {
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(wait):
		}
		reply, err := l.ask(ctx, url.Values{
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"device_code": {device},
		})
		if err != nil {
			continue
		}
		switch reply.Error {
		case "authorization_pending":
		case "slow_down":
			wait += 5 * time.Second
		case "expired_token":
			return "", nil
		default:
			return l.keep(reply)
		}
	}
}

func (l *Login) keep(reply tokenReply) (string, error) {
	if reply.AccessToken == "" || reply.RefreshToken == "" {
		return "", fmt.Errorf("Maple refused: %s", strings.TrimSpace(reply.Error+" "+reply.Description))
	}
	l.saved = &tokens{
		Access:  reply.AccessToken,
		Refresh: reply.RefreshToken,
		Expires: time.Now().Add(time.Duration(reply.ExpiresIn) * time.Second),
	}
	data, err := json.Marshal(l.saved)
	if err != nil {
		return "", err
	}
	return l.saved.Access, WriteFile(l.File, data)
}

func (l *Login) load() (*tokens, error) {
	data, err := os.ReadFile(l.File)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var saved tokens
	if json.Unmarshal(data, &saved) != nil || saved.Refresh == "" {
		return nil, nil
	}
	return &saved, nil
}

func (l *Login) ask(ctx context.Context, form url.Values) (tokenReply, error) {
	var reply tokenReply
	err := l.post(ctx, "/oauth2/token", form, &reply)
	return reply, err
}

func (l *Login) post(ctx context.Context, path string, form url.Values, answer any) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	form.Set("client_id", l.ClientID)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(l.API, "/")+"/api/auth"+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= 500 || response.StatusCode == http.StatusTooManyRequests {
		return fmt.Errorf("Maple answered %s", response.Status)
	}
	return json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(answer)
}

func WriteFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".partial-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if closed := file.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
