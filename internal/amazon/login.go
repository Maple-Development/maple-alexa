package amazon

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	home           = "amazon.com"
	appName        = "Maple"
	appVersion     = "2.2.651540.0"
	appAgent       = "AmazonWebView/Amazon Alexa/2.2.651540.0/iOS/18.3.1/iPhone"
	deviceType     = "A2IVLV5VM2W81"
	requestTimeout = 20 * time.Second
	maxAnswer      = 8 << 20
)

type Login struct {
	Refresh string `json:"refresh"`
	Serial  string `json:"serial"`
	Site    string `json:"site"`
}

type SignIn struct {
	HTTP *http.Client

	verifier string
	serial   string
}

func NewSignIn() *SignIn {
	return &SignIn{
		HTTP:     http.DefaultClient,
		verifier: base64.RawURLEncoding.EncodeToString(random(32)),
		serial:   strings.ToUpper(hex.EncodeToString(random(16))),
	}
}

func random(size int) []byte {
	data := make([]byte, size)
	_, _ = rand.Read(data)
	return data
}

func (s *SignIn) clientID() string {
	return hex.EncodeToString([]byte(s.serial + "#" + deviceType))
}

func (s *SignIn) Address() string {
	challenge := sha256.Sum256([]byte(s.verifier))
	const anyone = "http://specs.openid.net/auth/2.0/identifier_select"
	return "https://www." + home + "/ap/signin?" + url.Values{
		"openid.return_to":                 {"https://www." + home + "/ap/maplanding"},
		"openid.assoc_handle":              {"amzn_dp_project_dee_ios"},
		"openid.identity":                  {anyone},
		"openid.claimed_id":                {anyone},
		"pageId":                           {"amzn_dp_project_dee_ios"},
		"accountStatusPolicy":              {"P1"},
		"openid.mode":                      {"checkid_setup"},
		"openid.ns":                        {"http://specs.openid.net/auth/2.0"},
		"openid.ns.oa2":                    {"http://www." + home + "/ap/ext/oauth/2"},
		"openid.ns.pape":                   {"http://specs.openid.net/extensions/pape/1.0"},
		"openid.pape.max_auth_age":         {"0"},
		"openid.oa2.client_id":             {"device:" + s.clientID()},
		"openid.oa2.response_type":         {"code"},
		"openid.oa2.scope":                 {"device_auth_access"},
		"openid.oa2.code_challenge_method": {"S256"},
		"openid.oa2.code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"language":                         {"en_US"},
	}.Encode()
}

func (s *SignIn) Finish(ctx context.Context, landed string) (Login, error) {
	address, err := url.Parse(strings.TrimSpace(landed))
	if err != nil {
		return Login{}, errors.New("that isn't a web address")
	}
	code := address.Query().Get("openid.oa2.authorization_code")
	if code == "" {
		return Login{}, errors.New("that address has no sign-in code, so copy the whole address of the page you land on after signing in")
	}
	body, err := json.Marshal(map[string]any{
		"requested_extensions": []string{"device_info", "customer_info"},
		"cookies":              map[string]any{"website_cookies": []any{}, "domain": "." + home},
		"registration_data": map[string]string{
			"domain":           "Device",
			"app_version":      appVersion,
			"device_type":      deviceType,
			"device_name":      "%FIRST_NAME%'s%DUPE_STRATEGY_1ST%" + appName,
			"os_version":       "18.3.1",
			"device_serial":    s.serial,
			"device_model":     "iPhone",
			"app_name":         appName,
			"software_version": "1",
		},
		"auth_data": map[string]string{
			"client_id":          s.clientID(),
			"authorization_code": code,
			"code_verifier":      s.verifier,
			"code_algorithm":     "SHA-256",
			"client_domain":      "DeviceLegacy",
		},
		"user_context_map":     map[string]string{"frc": base64.StdEncoding.EncodeToString(random(313))},
		"requested_token_type": []string{"bearer", "mac_dms", "website_cookies"},
	})
	if err != nil {
		return Login{}, err
	}
	var answer struct {
		Response struct {
			Success struct {
				Tokens struct {
					Bearer struct {
						Refresh string `json:"refresh_token"`
					} `json:"bearer"`
				} `json:"tokens"`
			} `json:"success"`
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		} `json:"response"`
	}
	header := http.Header{
		"Content-Type":                {"application/json"},
		"X-Amzn-Identity-Auth-Domain": {"api." + home},
	}
	if _, err := call(ctx, s.HTTP, http.MethodPost, "https://api."+home+"/auth/register", header, body, &answer); err != nil && answer.Response.Error.Code == "" {
		return Login{}, err
	}
	refresh := answer.Response.Success.Tokens.Bearer.Refresh
	if refresh == "" {
		return Login{}, fmt.Errorf("Amazon refused the sign-in: %s %s", answer.Response.Error.Code, answer.Response.Error.Message)
	}
	return Login{Refresh: refresh, Serial: s.serial, Site: home}, nil
}

type statusError int

func (e statusError) Error() string {
	return fmt.Sprintf("Amazon answered %d %s", int(e), http.StatusText(int(e)))
}

func call(ctx context.Context, client *http.Client, method, address string, header http.Header, body []byte, answer any) (http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header = header.Clone()
	if request.Header.Get("User-Agent") == "" {
		request.Header.Set("User-Agent", appAgent)
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Accept-Language", "en-US")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer))
	if err != nil {
		return response.Header, err
	}
	failed := response.StatusCode < 200 || response.StatusCode > 299
	if answer != nil && len(data) > 0 {
		if err := json.Unmarshal(data, answer); err != nil && !failed {
			return response.Header, errors.New("Amazon sent an answer that isn't valid")
		}
	}
	if failed {
		return response.Header, statusError(response.StatusCode)
	}
	return response.Header, nil
}

func HTTP() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
