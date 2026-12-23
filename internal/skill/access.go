package skill

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	consentPage    = "https://www.amazon.com/ap/oa"
	tokenAddress   = "https://api.amazon.com/auth/o2/token"
	apiAddress     = "https://api.amazonalexa.com"
	scopes         = "alexa::ask:skills:readwrite alexa::ask:models:readwrite alexa::ask:skills:test alexa::ask:catalogs:read alexa::ask:catalogs:readwrite"
	requestTimeout = 30 * time.Second
	maxAnswer      = 4 << 20
)

var ErrSignedOut = errors.New("Amazon needs you to run setup again")

type Access struct {
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
	Refresh      string `json:"refresh"`
}

type Consent struct {
	Access Access
	Return string

	state    string
	verifier string
}

func NewConsent(id, secret, address string) *Consent {
	return &Consent{
		Access:   Access{ClientID: strings.TrimSpace(id), ClientSecret: strings.TrimSpace(secret)},
		Return:   address,
		state:    rand.Text(),
		verifier: rand.Text() + rand.Text(),
	}
}

func (c *Consent) Address() string {
	challenge := sha256.Sum256([]byte(c.verifier))
	return consentPage + "?" + url.Values{
		"client_id":             {c.Access.ClientID},
		"scope":                 {scopes},
		"response_type":         {"code"},
		"redirect_uri":          {c.Return},
		"state":                 {c.state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}.Encode()
}

func (c *Consent) Mine(answer url.Values) bool {
	return answer.Get("state") == c.state
}

func (c *Consent) Finish(ctx context.Context, client *http.Client, answer url.Values) (Access, error) {
	if !c.Mine(answer) {
		return Access{}, errors.New("that answer isn't for this setup")
	}
	if problem := answer.Get("error"); problem != "" {
		return Access{}, fmt.Errorf("Amazon said no: %s %s", problem, answer.Get("error_description"))
	}
	tokens, err := askToken(ctx, client, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {answer.Get("code")},
		"redirect_uri":  {c.Return},
		"client_id":     {c.Access.ClientID},
		"client_secret": {c.Access.ClientSecret},
		"code_verifier": {c.verifier},
	})
	if err != nil {
		return Access{}, err
	}
	if tokens.Refresh == "" {
		return Access{}, errors.New("Amazon didn't give lasting access")
	}
	access := c.Access
	access.Refresh = tokens.Refresh
	return access, nil
}

type tokenAnswer struct {
	Access      string `json:"access_token"`
	Refresh     string `json:"refresh_token"`
	Expires     int    `json:"expires_in"`
	Error       string `json:"error"`
	Description string `json:"error_description"`
}

func askToken(ctx context.Context, client *http.Client, form url.Values) (tokenAnswer, error) {
	var answer tokenAnswer
	header := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}
	data, err := send(ctx, client, http.MethodPost, tokenAddress, header, []byte(form.Encode()))
	_ = json.Unmarshal(data, &answer)
	switch {
	case answer.Error == "invalid_grant" || answer.Error == "invalid_client" || answer.Error == "unauthorized_client":
		return answer, fmt.Errorf("%w: %s", ErrSignedOut, answer.Description)
	case err != nil:
		return answer, err
	case answer.Access == "":
		return answer, errors.New("Amazon didn't give access")
	}
	return answer, nil
}

type problem struct {
	status int
	text   string
}

func (p problem) Error() string {
	return fmt.Sprintf("Amazon answered %d: %s", p.status, p.text)
}

func send(ctx context.Context, client *http.Client, method, address string, header http.Header, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header = header
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer))
	if err == nil && (response.StatusCode < 200 || response.StatusCode > 299) {
		err = problem{response.StatusCode, explain(data)}
	}
	return data, err
}

func explain(data []byte) string {
	var answer struct {
		Message    string `json:"message"`
		Violations []struct {
			Message string `json:"message"`
		} `json:"violations"`
	}
	_ = json.Unmarshal(data, &answer)
	text := answer.Message
	for _, violation := range answer.Violations {
		text += " " + violation.Message
	}
	if text == "" {
		text = string(data)
	}
	return strings.TrimSpace(text[:min(len(text), 500)])
}

type Client struct {
	HTTP   *http.Client
	Access Access

	mu    sync.Mutex
	token string
	until time.Time
}

func (c *Client) bearer(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.until) {
		return c.token, nil
	}
	answer, err := askToken(ctx, c.HTTP, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {c.Access.Refresh},
		"client_id":     {c.Access.ClientID},
		"client_secret": {c.Access.ClientSecret},
	})
	if err != nil {
		return "", err
	}
	c.token = answer.Access
	c.until = time.Now().Add(time.Duration(answer.Expires)*time.Second - time.Minute)
	return c.token, nil
}

func (c *Client) do(ctx context.Context, method, path string, body, answer any) error {
	token, err := c.bearer(ctx)
	if err != nil {
		return err
	}
	var data []byte
	if body != nil {
		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}
	header := http.Header{"Authorization": {"Bearer " + token}, "Content-Type": {"application/json"}}
	got, err := send(ctx, c.HTTP, method, apiAddress+path, header, data)
	if err != nil {
		return err
	}
	if answer != nil && len(got) > 0 {
		return json.Unmarshal(got, answer)
	}
	return nil
}
