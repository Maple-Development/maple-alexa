package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/alexa"
	"github.com/Maple-Development/maple-alexa/internal/skill"
)

const (
	returnPath  = "/setup/amazon"
	profilePage = "https://developer.amazon.com/loginwithamazon/console/site/lwa/overview.html"
	checkEvery  = time.Minute
	renewAfter  = 4 * time.Hour
	quietFor    = 20 * time.Minute
	retryAfter  = 10 * time.Minute
	maxMisses   = 2
)

func setupFile(data string) string {
	return filepath.Join(data, "skill.json")
}

func newSetup(data string, state skill.State) *skill.Setup {
	return &skill.Setup{
		File:   setupFile(data),
		State:  state,
		Client: &skill.Client{HTTP: http.DefaultClient, Access: state.Access},
		Say:    func(text string) { fmt.Println(text) },
		Wait:   skill.Pause,
	}
}

func loadSetup(data string) (*skill.Setup, error) {
	state, err := skill.Load(setupFile(data))
	if err != nil || !state.Ready {
		return nil, err
	}
	return newSetup(data, state), nil
}

func setUp(ctx context.Context, data, address, public, alias string, secret alexa.Secret) error {
	state, err := skill.Load(setupFile(data))
	if err != nil {
		return err
	}
	state.Public, state.Alias = strings.TrimRight(public, "/"), strings.ToLower(strings.TrimSpace(alias))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("stop the app first, because setup needs the same address: %w", err)
	}
	server := alexa.NewServer(public, secret, nil, nil, nil)
	returned := make(chan url.Values, 1)
	mux := http.NewServeMux()
	mux.Handle("/", server.Handler())
	mux.HandleFunc("GET "+returnPath, func(w http.ResponseWriter, r *http.Request) {
		text := "Amazon said yes. You can go back to setup."
		if problem := r.URL.Query().Get("error"); problem != "" {
			text = "Amazon said no: " + problem
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><title>Maple</title><p style=\"font:1.2rem system-ui;margin:3rem\">%s</p>", html.EscapeString(text))
		select {
		case returned <- r.URL.Query():
		default:
		}
	})
	web := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = web.Serve(listener) }()
	defer web.Close()

	if err := reachable(ctx, state.Public); err != nil {
		return err
	}
	setup := newSetup(data, state)
	setup.Endpoint = server.Endpoint()
	if state.Access.Refresh == "" {
		if err := allow(ctx, setup, returned); err != nil {
			return err
		}
	}
	if err := setup.Run(ctx); err != nil {
		if errors.Is(err, skill.ErrSignedOut) {
			setup.State.Access = skill.Access{}
			err = errors.Join(err, setup.Save())
		}
		return err
	}
	fmt.Printf("\nDone. Play something on an Echo from Maple, or say \"Alexa, play Maple Mix on %s\".\n", setup.State.Alias)
	return nil
}

func reachable(ctx context.Context, public string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, public+"/icon-small.png", nil)
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err == nil {
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "image/png" {
			err = fmt.Errorf("it answered %s", response.Status)
		}
	}
	if err != nil {
		return fmt.Errorf("couldn't reach this app at %s, so check that the address leads here: %w", public, err)
	}
	return nil
}

func allow(ctx context.Context, setup *skill.Setup, returned <-chan url.Values) error {
	back := setup.State.Public + returnPath
	fmt.Printf(`
Amazon needs to know this app before it can make a skill for you.

1. Open %s and sign in with the account your Echos are on.
2. Choose "Create a New Security Profile". Name it Maple, add any description, and use https://maple.music/privacy as the privacy notice. Save.
3. Next to it, open the menu and choose "Web Settings", then "Edit".
4. Under "Allowed Return URLs", add this, and save:

   %s

5. Copy the Client ID and Client Secret from the same page.

`, profilePage, back)
	lines := make(chan string)
	go func() {
		defer close(lines)
		reader := bufio.NewReader(os.Stdin)
		for {
			line, err := reader.ReadString('\n')
			if line = strings.TrimSpace(line); line != "" {
				lines <- line
			}
			if err != nil {
				return
			}
		}
	}()
	ask := func(question string) (string, error) {
		fmt.Print(question + ": ")
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case line, ok := <-lines:
			if !ok {
				return "", errors.New("setup needs an answer to that")
			}
			return line, nil
		}
	}
	id, err := ask("Client ID")
	if err != nil {
		return err
	}
	secret, err := ask("Client Secret")
	if err != nil {
		return err
	}
	consent := skill.NewConsent(id, secret, back)
	fmt.Printf("\nNow open this and choose Allow:\n\n%s\n\n", consent.Address())
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case answer := <-returned:
			if !consent.Mine(answer) {
				continue
			}
			access, err := consent.Finish(ctx, http.DefaultClient, answer)
			if err != nil {
				return err
			}
			setup.State.Access, setup.Client.Access = access, access
			return setup.Save()
		}
	}
}

func keep(ctx context.Context, setup *skill.Setup, server *alexa.Server) {
	setup.Say = func(text string) { slog.Info(text) }
	var tried time.Time
	for {
		last, misses := server.Activity()
		old := time.Since(setup.State.Renewed) > renewAfter && time.Since(last) > quietFor
		if (old || misses >= maxMisses) && time.Since(tried) > retryAfter {
			tried = time.Now()
			if err := setup.Renew(ctx); err != nil {
				slog.Warn("couldn't refresh the skill", "error", err)
			} else {
				server.Renewed()
				slog.Info("refreshed the skill")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(checkEvery):
		}
	}
}
