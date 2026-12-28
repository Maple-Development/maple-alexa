package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/alexa"
	"github.com/Maple-Development/maple-alexa/internal/amazon"
	"github.com/Maple-Development/maple-alexa/internal/covers"
	"github.com/Maple-Development/maple-alexa/internal/maple"
	"github.com/Maple-Development/maple-alexa/internal/socketio"
	"github.com/Maple-Development/maple-alexa/internal/songs"
)

func main() {
	if err := run(); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	if err := loadSettings(settingsFile); err != nil {
		return err
	}
	api := flag.String("api", env("MAPLE_API", "https://api.maple.music"), "address of Maple's API")
	data := flag.String("data", env("MAPLE_DATA", "data"), "folder for songs and the saved logins")
	songLimit, err := strconv.ParseInt(env("SONG_LIMIT", "5000"), 10, 64)
	if err != nil || songLimit <= 0 {
		return errors.New("SONG_LIMIT should be a number of MB, like 5000")
	}
	limit := flag.Int64("limit", songLimit, "how many MB of songs to keep")
	host := flag.String("device", env("DEVICE_NAME", hostname()), "what to call this device in Maple")
	names := flag.String("names", "Echo", "names of the speakers, separated by commas, when you haven't signed in to Amazon")
	only := flag.String("echos", os.Getenv("ECHOS"), "names of the only Echos to use, separated by commas")
	share := flag.String("share", os.Getenv("SHARE_ECHOS"), "names of the only Echos to share to Maple, separated by commas, or none")
	public := flag.String("public", os.Getenv("PUBLIC_URL"), "https address Alexa can reach this at")
	listen := flag.String("listen", "127.0.0.1:3100", "address to listen on")
	ffmpeg := flag.String("ffmpeg", env("FFMPEG", "ffmpeg"), "path to ffmpeg")
	alias := flag.String("skill", env("SKILL_NAME", "maple music"), "what you call the skill when you talk to Alexa")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if flag.Arg(0) == "amazon" {
		return signIn(ctx, *data)
	}
	if !strings.HasPrefix(*public, "https://") {
		return errors.New("set -public to the https address Alexa can reach this at")
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(128 << 20)
	}
	secret, err := alexa.LoadSecret(filepath.Join(*data, "alexa.json"))
	if err != nil {
		return err
	}
	if flag.Arg(0) == "setup" {
		return setUp(ctx, *data, *listen, *public, *alias, secret)
	}

	tokens, err := login(*api, *data)
	if err != nil {
		return err
	}
	store, err := songs.Open(filepath.Join(*data, "songs"), *limit<<20)
	if err != nil {
		return err
	}
	converter := &alexa.Converter{FFmpeg: *ffmpeg, Folder: filepath.Join(*data, "converted")}
	if err := converter.Open(); err != nil {
		return err
	}
	pictures := &covers.Covers{FFmpeg: *ffmpeg, Folder: filepath.Join(*data, "covers"), Store: store}
	if err := pictures.Open(); err != nil {
		return err
	}
	client, err := loadAmazon(*data)
	if err != nil {
		return err
	}
	keeper, err := loadSetup(*data)
	if err != nil {
		return err
	}
	home := &house{
		host:      strings.TrimSpace(*host),
		api:       *api,
		tokens:    tokens,
		store:     store,
		converter: converter,
		covers:    pictures,
		skill:     alexa.NewServer(*public, secret, store, converter, pictures),
		file:      filepath.Join(*data, "speakers.json"),
		client:    client,
		alias:     *alias,
		keeper:    keeper,
		only:      split(plain(*only)),
		share:     split(plain(*share)),
	}
	if keeper != nil {
		home.alias = keeper.State.Alias
		address := strings.TrimRight(*public, "/")
		if keeper.State.Public != address {
			keeper.State.Renewed = time.Time{}
		}
		keeper.State.Public, keeper.Endpoint = address, home.skill.Endpoint()
	} else {
		slog.Warn("Alexa doesn't know about Maple yet, so run setup first")
	}
	if err := home.open(); err != nil {
		return err
	}
	return serve(ctx, *listen, home, split(*names))
}

func serve(ctx context.Context, address string, home *house, names []string) error {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer home.workers.Wait()
	defer cancel()
	server := &http.Server{
		Handler:           home.skill.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	slog.Info("ready for Alexa", "endpoint", home.skill.Endpoint(), "listening", address)
	home.workers.Go(func() { home.covers.Run(ctx) })
	if home.keeper != nil {
		home.workers.Go(func() { home.keep(ctx) })
	}
	done := make(chan error, 2)
	go func() { done <- server.Serve(listener) }()
	if home.client != nil {
		go func() {
			if home.keeper != nil && home.keeper.State.Renewed.IsZero() {
				slog.Info("telling Alexa about this app's new address")
				if err := home.refresh(ctx); err != nil {
					slog.Warn("couldn't refresh the skill", "error", err)
				}
			}
			done <- home.watch(ctx)
		}()
	} else if err := home.named(ctx, names); err != nil {
		return err
	}
	select {
	case err = <-done:
	case <-ctx.Done():
		err = ctx.Err()
	}
	cancel()
	closing, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	_ = server.Shutdown(closing)
	return err
}

func signIn(ctx context.Context, data string) error {
	signIn := amazon.NewSignIn()
	fmt.Printf("\n1. Open this address and sign in with the Amazon account your Echos are on:\n\n%s\n\n", signIn.Address())
	fmt.Print("2. You'll land on a page that may look broken. Copy its whole address, paste it here, and press Enter:\n\n")
	landed := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		landed <- line
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case address := <-landed:
		signIn.HTTP = amazon.HTTP()
		login, err := signIn.Finish(ctx, address)
		if err != nil {
			return err
		}
		saved, err := json.Marshal(login)
		if err != nil {
			return err
		}
		if err := maple.WriteFile(amazonFile(data), saved); err != nil {
			return err
		}
		return showEchos(ctx, &amazon.Client{HTTP: amazon.HTTP(), Login: login})
	}
}

func showEchos(ctx context.Context, client *amazon.Client) error {
	devices, err := client.Devices(ctx)
	if err != nil {
		return fmt.Errorf("signed in, but couldn't list your Echos: %w", err)
	}
	fmt.Printf("\nSigned in. Maple can play on %d of the %d devices on this account:\n", len(amazon.Echos(devices)), len(devices))
	echos := amazon.Echos(devices)
	slices.SortFunc(devices, func(a, b amazon.Device) int { return strings.Compare(a.Name, b.Name) })
	for _, device := range devices {
		note := "can't play Maple"
		if _, ok := echos[device.Serial]; ok {
			note = "ready"
		} else if device.PlaysMusicSkills() {
			note = "offline"
		}
		fmt.Printf("- %s (%s): %s\n", device.Name, device.Family, note)
	}
	return nil
}

func hostname() string {
	name, _ := os.Hostname()
	return name
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func split(names string) []string {
	var list []string
	for name := range strings.SplitSeq(names, ",") {
		if name = strings.TrimSpace(name); name != "" && !slices.Contains(list, name) {
			list = append(list, name)
		}
	}
	return list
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

func newID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	id[6], id[8] = id[6]&0x0f|0x40, id[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}
