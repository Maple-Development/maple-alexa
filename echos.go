package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/alexa"
	"github.com/Maple-Development/maple-alexa/internal/amazon"
	"github.com/Maple-Development/maple-alexa/internal/covers"
	"github.com/Maple-Development/maple-alexa/internal/maple"
	"github.com/Maple-Development/maple-alexa/internal/player"
	"github.com/Maple-Development/maple-alexa/internal/skill"
	"github.com/Maple-Development/maple-alexa/internal/socketio"
	"github.com/Maple-Development/maple-alexa/internal/songs"
)

const (
	lookEvery  = 2 * time.Minute
	missesLeft = 2
	wakeUp     = 5 * time.Second
	checkReady = 200 * time.Millisecond
)

type house struct {
	host      string
	api       string
	tokens    socketio.TokenSource
	store     *songs.Store
	converter *alexa.Converter
	covers    *covers.Covers
	skill     *alexa.Server
	file      string
	saved     map[string]place

	client      *amazon.Client
	alias       string
	only        []string
	share       []string
	shareDenied atomic.Bool
	keeper      *skill.Setup

	workers sync.WaitGroup
	running map[string]*running
	off     sync.RWMutex
}

func (h *house) refresh(ctx context.Context) error {
	h.off.Lock()
	defer h.off.Unlock()
	if err := h.keeper.Renew(ctx); err != nil {
		return err
	}
	h.skill.Renewed()
	return skill.Pause(ctx, wakeUp)
}

func (h *house) ready(ctx context.Context) error {
	for !h.off.TryRLock() {
		if err := skill.Pause(ctx, checkReady); err != nil {
			return errors.New("the skill is still refreshing")
		}
	}
	h.off.RUnlock()
	return nil
}

type place struct {
	ID string `json:"id"`
}

type running struct {
	echo   *amazon.Echo
	cancel context.CancelFunc
	misses int
	done   <-chan struct{}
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
	given := place{ID: newID()}
	h.saved[key] = given
	data, err := json.MarshalIndent(h.saved, "", "\t")
	if err != nil {
		return given, err
	}
	return given, maple.WriteFile(h.file, data)
}

func (h *house) add(ctx context.Context, name string, at place, speaker player.Speaker) (<-chan struct{}, error) {
	client, err := socketio.New(h.api, h.tokens)
	if err != nil {
		return nil, err
	}
	device := &player.Device{
		ID:          at.ID,
		Name:        name,
		Host:        h.host,
		API:         h.api,
		Client:      client,
		Store:       h.store,
		Speaker:     speaker,
		Prepare:     h.converter.Prepare,
		Share:       h.shares(name),
		ShareDenied: &h.shareDenied,
	}
	device.Memory = filepath.Join(filepath.Dir(h.file), "queues", at.ID+".json")
	if h.covers != nil {
		device.Artwork = h.covers
	}
	device.Init()
	h.skill.Add(device.ID, device)
	done := make(chan struct{})
	h.workers.Go(func() {
		defer close(done)
		defer h.skill.Remove(device.ID)
		if err := device.Run(ctx); err != nil && ctx.Err() == nil {
			slog.Error("a speaker stopped", "device", name, "error", err)
		}
	})
	return done, nil
}

func (h *house) named(ctx context.Context, names []string) error {
	for _, name := range names {
		at, err := h.place(name)
		if err == nil {
			_, err = h.add(ctx, name, at, player.ByVoice{})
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
			h.update(ctx, h.chosen(amazon.Echos(devices)))
			if first && len(h.running) == 0 {
				slog.Warn("none of your Echos are online", "looking for", h.only)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lookEvery):
		}
	}
}

func (h *house) chosen(echos map[string][2]amazon.Device) map[string][2]amazon.Device {
	if len(h.only) > 0 {
		maps.DeleteFunc(echos, func(_ string, found [2]amazon.Device) bool {
			return !slices.ContainsFunc(h.only, func(name string) bool { return strings.EqualFold(name, plain(found[0].Name)) })
		})
	}
	return echos
}

func (h *house) shares(name string) bool {
	if len(h.share) == 0 {
		return true
	}
	if len(h.share) == 1 && strings.EqualFold(h.share[0], "none") {
		return false
	}
	return slices.ContainsFunc(h.share, func(want string) bool { return strings.EqualFold(want, plain(name)) })
}

func plain(name string) string {
	return strings.TrimSpace(strings.ReplaceAll(name, "’", "'"))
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
			if known.echo.Device.Name == found[0].Name {
				known.echo.SpeakThrough(found[1])
				continue
			}
			slog.Info("an Echo was renamed", "from", known.echo.Device.Name, "to", found[0].Name)
			known.cancel()
			<-known.done
			delete(h.running, serial)
		}
		at, err := h.place(serial)
		if err != nil {
			slog.Warn("couldn't add an Echo", "device", found[0].Name, "error", err)
			continue
		}
		echo := &amazon.Echo{Client: h.client, Device: found[0], Skill: h.alias, Expect: func() { h.skill.Expect(at.ID) }, Ready: h.ready}
		echo.SpeakThrough(found[1])
		running := &running{echo: echo}
		var inside context.Context
		inside, running.cancel = context.WithCancel(ctx)
		if running.done, err = h.add(inside, found[0].Name, at, echo); err != nil {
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
