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
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Cattn/maple-alexa/internal/alexa"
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
	public := flag.String("public", os.Getenv("PUBLIC_URL"), "https address Alexa can reach this at")
	listen := flag.String("listen", "127.0.0.1:3100", "address to listen on")
	ffmpeg := flag.String("ffmpeg", env("FFMPEG", "ffmpeg"), "path to ffmpeg")
	flag.Parse()
	if !strings.HasPrefix(*public, "https://") {
		return errors.New("set -public to the https address Alexa can reach this at")
	}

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
	secret, err := alexa.LoadSecret(filepath.Join(*data, "alexa.json"))
	if err != nil {
		return err
	}
	converter := &alexa.Converter{FFmpeg: *ffmpeg, Folder: filepath.Join(*data, "converted")}
	if err := converter.Open(); err != nil {
		return err
	}
	skill := alexa.NewServer(*public, secret, store, converter)
	var devices []*player.Device
	for at, name := range slices.Sorted(maps.Keys(ids)) {
		client, err := socketio.New(*api, tokens)
		if err != nil {
			return err
		}
		device := &player.Device{
			ID:      ids[name],
			Name:    name,
			API:     *api,
			Client:  client,
			Store:   store,
			Speaker: player.ByVoice{},
			Prepare: converter.Prepare,
		}
		device.Init()
		skill.Add(device.ID, fmt.Sprintf("playlist.maple-%d", at+1), device)
		devices = append(devices, device)
	}
	return serve(ctx, *listen, skill, devices)
}

func serve(ctx context.Context, address string, skill *alexa.Server, devices []*player.Device) error {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	server := &http.Server{
		Handler:           skill.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	slog.Info("ready for Alexa", "endpoint", skill.Endpoint(), "listening", address)
	done := make(chan error, len(devices)+1)
	go func() { done <- server.Serve(listener) }()
	for _, device := range devices {
		go func() { done <- device.Run(ctx) }()
	}
	err = <-done
	cancel()
	closing, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	_ = server.Shutdown(closing)
	for range devices {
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
