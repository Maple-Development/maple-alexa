package skill

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/maple"
)

const (
	playlistType  = "AMAZON.MusicPlaylist"
	playlistUsage = "AlexaMusic.Catalog.MusicPlaylist"
	catalogTitle  = "Maple"
	settle        = time.Minute
)

type State struct {
	Access   Access `json:"access"`
	Alias    string `json:"alias"`
	Public   string `json:"public"`
	SkillID  string `json:"skillId,omitempty"`
	Catalog  string `json:"catalogId,omitempty"`
	Uploaded string `json:"uploadId,omitempty"`
	Ready    bool   `json:"ready,omitempty"`

	Renewed time.Time `json:"renewed,omitzero"`
}

func Load(file string) (State, error) {
	var state State
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &state)
	}
	if err != nil {
		return state, fmt.Errorf("%s can't be read: %w", file, err)
	}
	return state, nil
}

type Setup struct {
	File     string
	State    State
	Client   *Client
	Endpoint string
	Say      func(text string)
	Wait     func(ctx context.Context, length time.Duration) error
}

func Pause(ctx context.Context, length time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(length):
		return nil
	}
}

func (s *Setup) Save() error {
	data, err := json.MarshalIndent(s.State, "", "\t")
	if err != nil {
		return err
	}
	return maple.WriteFile(s.File, data)
}

func (s *Setup) Run(ctx context.Context) error {
	for _, step := range []func(context.Context) error{s.makeSkill, s.makeCatalog, s.upload, s.learn} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	s.Say("Turning the skill on. This takes a minute…")
	return s.Renew(ctx)
}

func (s *Setup) manifest() object {
	return object{"manifest": manifest(s.State.Alias, s.State.Public, s.Endpoint)}
}

func (s *Setup) stage(rest string) string {
	return "/v1/skills/" + url.PathEscape(s.State.SkillID) + "/stages/development/" + rest
}

func (s *Setup) makeSkill(ctx context.Context) error {
	if s.State.SkillID != "" {
		err := s.Client.do(ctx, http.MethodGet, s.stage("manifest"), nil, nil)
		if !missing(err) {
			return err
		}
		s.State.SkillID, s.State.Uploaded, s.State.Ready = "", "", false
	}
	var vendors struct {
		Vendors []struct{ ID, Name string } `json:"vendors"`
	}
	if err := s.Client.do(ctx, http.MethodGet, "/v1/vendors", nil, &vendors); err != nil {
		return err
	}
	if len(vendors.Vendors) == 0 {
		return errors.New("this Amazon account isn't a developer yet, so open https://developer.amazon.com/alexa/console/ask once and accept the terms")
	}
	s.Say("Making the skill…")
	body := s.manifest()
	body["vendorId"] = vendors.Vendors[0].ID
	var made struct {
		SkillID string `json:"skillId"`
	}
	if err := s.Client.do(ctx, http.MethodPost, "/v1/skills", body, &made); err != nil {
		return err
	}
	if made.SkillID == "" {
		return errors.New("Amazon didn't say which skill it made")
	}
	s.State.SkillID = made.SkillID
	if err := s.Save(); err != nil {
		return err
	}
	return s.accepted(ctx)
}

func missing(err error) bool {
	var problem problem
	return errors.As(err, &problem) && problem.status == http.StatusNotFound
}

func (s *Setup) accepted(ctx context.Context) error {
	return s.until(ctx, "the skill", 40, 3*time.Second, func() (bool, error) {
		var status struct {
			Manifest struct {
				Last struct {
					Status string
					Errors []struct{ Message string }
				} `json:"lastUpdateRequest"`
			} `json:"manifest"`
		}
		path := "/v1/skills/" + url.PathEscape(s.State.SkillID) + "/status?resource=manifest"
		if err := s.Client.do(ctx, http.MethodGet, path, nil, &status); err != nil {
			return false, err
		}
		if last := status.Manifest.Last; last.Status == "FAILED" {
			var reasons []string
			for _, reason := range last.Errors {
				reasons = append(reasons, reason.Message)
			}
			return false, fmt.Errorf("Amazon refused the skill: %s", strings.Join(reasons, " "))
		}
		return status.Manifest.Last.Status == "SUCCEEDED", nil
	})
}

func (s *Setup) until(ctx context.Context, what string, tries int, every time.Duration, check func() (bool, error)) error {
	for range tries {
		if done, err := check(); done || err != nil {
			return err
		}
		if err := s.Wait(ctx, every); err != nil {
			return err
		}
	}
	return fmt.Errorf("Amazon is still working on %s, so run setup again later to carry on", what)
}

func (s *Setup) makeCatalog(ctx context.Context) error {
	if s.State.Catalog != "" {
		return nil
	}
	var vendors struct {
		Vendors []struct{ ID string } `json:"vendors"`
	}
	if err := s.Client.do(ctx, http.MethodGet, "/v1/vendors", nil, &vendors); err != nil {
		return err
	}
	if len(vendors.Vendors) == 0 {
		return errors.New("this Amazon account isn't a developer any more")
	}
	var made struct{ ID string }
	if err := s.Client.do(ctx, http.MethodPost, "/v0/catalogs", object{
		"vendorId": vendors.Vendors[0].ID,
		"title":    catalogTitle,
		"type":     playlistType,
		"usage":    playlistUsage,
	}, &made); err != nil {
		return err
	}
	if made.ID == "" {
		return errors.New("Amazon didn't say which catalog it made")
	}
	s.State.Catalog = made.ID
	return s.Save()
}

func (s *Setup) upload(ctx context.Context) error {
	if s.State.Uploaded != "" {
		return nil
	}
	s.Say("Teaching Alexa your playlist's name…")
	skill, catalogID := url.PathEscape(s.State.SkillID), url.PathEscape(s.State.Catalog)
	if err := s.Client.do(ctx, http.MethodPut, "/v0/skills/"+skill+"/catalogs/"+catalogID, nil, nil); err != nil {
		return err
	}
	data, err := catalog(time.Now())
	if err != nil {
		return err
	}
	var started struct {
		ID    string `json:"id"`
		Parts []struct {
			URL    string `json:"url"`
			Number int    `json:"partNumber"`
		} `json:"presignedUploadParts"`
	}
	path := "/v0/catalogs/" + catalogID + "/uploads"
	if err := s.Client.do(ctx, http.MethodPost, path, object{"numberOfUploadParts": 1}, &started); err != nil {
		return err
	}
	if started.ID == "" || len(started.Parts) == 0 {
		return errors.New("Amazon didn't say where to upload")
	}
	tag, err := s.put(ctx, started.Parts[0].URL, data)
	if err != nil {
		return err
	}
	parts := []object{{"eTag": tag, "partNumber": max(started.Parts[0].Number, 1)}}
	if err := s.Client.do(ctx, http.MethodPost, path+"/"+url.PathEscape(started.ID), object{"partETags": parts}, nil); err != nil {
		return err
	}
	s.State.Uploaded = started.ID
	return s.Save()
}

func (s *Setup) put(ctx context.Context, address string, data []byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, address, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	response, err := s.Client.HTTP.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxAnswer))
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the upload got %s", response.Status)
	}
	return response.Header.Get("ETag"), nil
}

func (s *Setup) learn(ctx context.Context) error {
	if s.State.Ready {
		return nil
	}
	s.Say("Waiting for Alexa to learn it. This usually takes 15 to 30 minutes, and only happens once…")
	path := "/v0/catalogs/" + url.PathEscape(s.State.Catalog) + "/uploads/" + url.PathEscape(s.State.Uploaded)
	err := s.until(ctx, "your playlist's name", 360, 15*time.Second, func() (bool, error) {
		var upload struct {
			Steps []struct{ Name, Status string } `json:"ingestionSteps"`
		}
		if err := s.Client.do(ctx, http.MethodGet, path, nil, &upload); err != nil {
			return false, err
		}
		for _, step := range upload.Steps {
			if step.Status == "FAILED" && slices.Contains([]string{"UPLOAD", "SCHEMA_VALIDATION", "ER_INGESTION"}, step.Name) {
				s.State.Uploaded = ""
				return false, errors.Join(errors.New("Amazon refused the name, so run setup again to retry"), s.Save())
			}
			if step.Name == "ER_INGESTION" && step.Status == "SUCCEEDED" {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		return err
	}
	s.State.Ready = true
	return s.Save()
}

func (s *Setup) Renew(ctx context.Context) error {
	if err := s.Client.do(ctx, http.MethodPut, s.stage("manifest"), s.manifest(), nil); err != nil {
		return err
	}
	if err := s.accepted(ctx); err != nil {
		return err
	}
	if err := s.Client.do(ctx, http.MethodDelete, s.stage("enablement"), nil, nil); err != nil && !missing(err) {
		return err
	}
	if err := s.Wait(ctx, settle); err != nil {
		return err
	}
	if err := s.Client.do(ctx, http.MethodPut, s.stage("enablement"), nil, nil); err != nil {
		return err
	}
	s.State.Renewed = time.Now()
	return s.Save()
}
