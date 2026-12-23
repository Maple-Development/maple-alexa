package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/Cattn/maple-alexa/internal/maple"
	"github.com/Cattn/maple-alexa/internal/player"
	"github.com/Cattn/maple-alexa/internal/socketio"
	"github.com/Cattn/maple-alexa/internal/songs"
)

func main() {
	if err := run(); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	api := flag.String("api", env("MAPLE_API", "https://api.maple.music"), "address of Maple's API")
	data := flag.String("data", env("MAPLE_DATA", "data"), "folder for songs and the saved login")
	limit := flag.Int64("limit", 5000, "how many MB of songs to keep")
	names := flag.String("names", "Echo", "names of the speakers, separated by commas")
	flag.Parse()

	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(128 << 20)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	tokens, err := login(*api, *data)
	if err != nil {
		return err
	}
	store, err := songs.Open(filepath.Join(*data, "songs"), *limit<<20)
	if err != nil {
		return err
	}
	ids, err := deviceIDs(filepath.Join(*data, "devices.json"), strings.Split(*names, ","))
	if err != nil {
		return err
	}
	done := make(chan error, len(ids))
	for name, id := range ids {
		client, err := socketio.New(*api, tokens)
		if err != nil {
			return err
		}
		device := &player.Device{ID: id, Name: name, API: *api, Client: client, Store: store, Speaker: &player.Silent{}}
		go func() { done <- device.Run(ctx) }()
	}
	for range ids {
		err = errors.Join(err, <-done)
	}
	return err
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func login(api, data string) (socketio.TokenSource, error) {
	if token := os.Getenv("MAPLE_TOKEN"); token != "" {
		return maple.PersonalToken(token), nil
	}
	clientID := os.Getenv("MAPLE_CLIENT_ID")
	if clientID == "" {
		return nil, errors.New("set MAPLE_TOKEN or MAPLE_CLIENT_ID first")
	}
	return &maple.Login{
		API:      api,
		ClientID: clientID,
		File:     filepath.Join(data, "login.json"),
		Show: func(code, link string) {
			fmt.Printf("\nOpen %s and choose Allow. The code is %s.\n\n", link, code)
		},
	}, nil
}

func deviceIDs(file string, names []string) (map[string]string, error) {
	saved := map[string]string{}
	data, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		if err := json.Unmarshal(data, &saved); err != nil {
			return nil, fmt.Errorf("%s is damaged: %w", file, err)
		}
	}
	ids := map[string]string{}
	for _, name := range names {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		if saved[name] == "" {
			saved[name] = newID()
		}
		ids[name] = saved[name]
	}
	if len(ids) == 0 {
		return nil, errors.New("name at least one speaker")
	}
	data, err = json.MarshalIndent(saved, "", "\t")
	if err != nil {
		return nil, err
	}
	return ids, maple.WriteFile(file, data)
}

func newID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	id[6], id[8] = id[6]&0x0f|0x40, id[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}
