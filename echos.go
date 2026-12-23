package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Cattn/maple-alexa/internal/alexa"
	"github.com/Cattn/maple-alexa/internal/amazon"
	"github.com/Cattn/maple-alexa/internal/maple"
	"github.com/Cattn/maple-alexa/internal/player"
	"github.com/Cattn/maple-alexa/internal/socketio"
	"github.com/Cattn/maple-alexa/internal/songs"
)

const (
	lookEvery  = 2 * time.Minute
	missesLeft = 2
)

var numbers = []string{
	"one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten",
	"eleven", "twelve", "thirteen", "fourteen", "fifteen", "sixteen", "seventeen", "eighteen", "nineteen", "twenty",
}

type house struct {
	api       string
	tokens    socketio.TokenSource
	store     *songs.Store
	converter *alexa.Converter
	skill     *alexa.Server
	file      string
	saved     map[string]place

	client   *amazon.Client
	alias    string
	playlist string

	workers sync.WaitGroup
	running map[string]*running
}

type place struct {
	ID     string `json:"id"`
	Number int    `json:"number"`
}

type running struct {
	echo   *amazon.Echo
	cancel context.CancelFunc
	misses int
}

func (h *house) open() error {
	h.saved, h.running = map[string]place{}, map[string]*running{}
	data, err := os.ReadFile(h.file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &h.saved); err != nil {
		return fmt.Errorf("%s is damaged: %w", h.file, err)
	}
	return nil
}

func (h *house) place(key string) (place, error) {
	if saved, ok := h.saved[key]; ok {
		return saved, nil
	}
	used := map[int]bool{}
	for _, saved := range h.saved {
		used[saved.Number] = true
	}
	given := place{ID: newID()}
	for number := 1; number <= len(numbers); number++ {
		if !used[number] {
			given.Number = number
			break
		}
	}
	if given.Number == 0 {
		return given, fmt.Errorf("there's only room for %d speakers", len(numbers))
	}
	h.saved[key] = given
	data, err := json.MarshalIndent(h.saved, "", "\t")
	if err != nil {
		return given, err
	}
	return given, maple.WriteFile(h.file, data)
}

func (h *house) add(ctx context.Context, name string, at place, speaker player.Speaker) error {
	client, err := socketio.New(h.api, h.tokens)
	if err != nil {
		return err
	}
	device := &player.Device{
		ID:      at.ID,
		Name:    name,
		API:     h.api,
		Client:  client,
		Store:   h.store,
		Speaker: speaker,
		Prepare: h.converter.Prepare,
	}
	device.Init()
	h.skill.Add(device.ID, fmt.Sprintf("playlist.maple-%d", at.Number), device)
	h.workers.Go(func() {
		defer h.skill.Remove(device.ID)
		if err := device.Run(ctx); err != nil && ctx.Err() == nil {
			slog.Error("a speaker stopped", "device", name, "error", err)
		}
	})
	return nil
}

func (h *house) named(ctx context.Context, names []string) error {
	for _, name := range names {
		at, err := h.place(name)
		if err == nil {
			err = h.add(ctx, name, at, player.ByVoice{})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (h *house) watch(ctx context.Context) error {
	for first := true; ; first = false {
		devices, err := h.client.Devices(ctx)
		if errors.Is(err, amazon.ErrSignedOut) {
			return err
		}
		if err != nil {
			slog.Warn("couldn't list your Echos", "error", err)
		} else {
			h.update(ctx, amazon.Echos(devices))
			if first && len(h.running) == 0 {
				slog.Warn("no Echos are online on this Amazon account", "devices", len(devices))
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lookEvery):
		}
	}
}

func (h *house) update(ctx context.Context, echos map[string][2]amazon.Device) {
	for serial, known := range h.running {
		if _, ok := echos[serial]; ok {
			known.misses = 0
		} else if known.misses++; known.misses >= missesLeft {
			slog.Info("an Echo went away", "device", known.echo.Device.Name)
			known.cancel()
			delete(h.running, serial)
		}
	}
	for serial, found := range echos {
		if known := h.running[serial]; known != nil {
			known.echo.SpeakThrough(found[1])
			continue
		}
		at, err := h.place(serial)
		if err != nil {
			slog.Warn("couldn't add an Echo", "device", found[0].Name, "error", err)
			continue
		}
		phrase := h.playlist
		if phrase == "" {
			phrase = "queue " + numbers[at.Number-1]
		}
		echo := &amazon.Echo{Client: h.client, Device: found[0], Skill: h.alias, Phrase: phrase}
		echo.SpeakThrough(found[1])
		running := &running{echo: echo}
		var inside context.Context
		inside, running.cancel = context.WithCancel(ctx)
		if err := h.add(inside, found[0].Name, at, echo); err != nil {
			running.cancel()
			slog.Warn("couldn't add an Echo", "device", found[0].Name, "error", err)
			continue
		}
		h.running[serial] = running
	}
}

func amazonFile(data string) string {
	return filepath.Join(data, "amazon.json")
}

func loadAmazon(data string) (*amazon.Client, error) {
	saved, err := os.ReadFile(amazonFile(data))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var login amazon.Login
	if err := json.Unmarshal(saved, &login); err != nil || login.Refresh == "" {
		return nil, errors.New("the saved Amazon sign-in is damaged, so sign in again")
	}
	return &amazon.Client{HTTP: amazon.HTTP(), Login: login}, nil
}
