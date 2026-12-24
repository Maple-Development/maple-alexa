package amazon

import (
	"context"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/Maple-Development/maple-alexa/internal/player"
)

type Echo struct {
	Client *Client
	Device Device
	Skill  string
	Expect func()
	Ready  func(ctx context.Context) error

	through atomic.Pointer[Device]
}

func (e *Echo) SpeakThrough(device Device) {
	e.through.Store(&device)
}

func (e *Echo) Start(ctx context.Context) error {
	words := "ask " + e.Skill + " to play maple mix"
	through := e.through.Load()
	if through == nil {
		through = &e.Device
	}
	if through.Serial != e.Device.Serial {
		words += " on " + speakable(e.Device.Name)
	}
	if e.Ready != nil {
		if err := e.Ready(ctx); err != nil {
			return err
		}
	}
	if e.Expect != nil {
		e.Expect()
	}
	return e.Client.Say(ctx, *through, words)
}

func (e *Echo) Skip(ctx context.Context) error   { return e.Client.Press(ctx, e.Device, "Next") }
func (e *Echo) Pause(ctx context.Context) error  { return e.Client.Press(ctx, e.Device, "Pause") }
func (e *Echo) Resume(ctx context.Context) error { return e.Client.Press(ctx, e.Device, "Play") }

func (e *Echo) SetVolume(ctx context.Context, volume int) error {
	return e.Client.SetVolume(ctx, e.Device, volume)
}

func (e *Echo) State(ctx context.Context) (player.State, error) {
	playing, err := e.Client.Playing(ctx, e.Device)
	if err != nil {
		return player.State{}, err
	}
	state := player.State{
		Playing:  playing.State == "PLAYING",
		Paused:   playing.State == "PAUSED",
		Title:    playing.Info.Title,
		Position: time.Duration(playing.Progress.At * float64(time.Second)),
		Length:   time.Duration(playing.Progress.Length * float64(time.Second)),
		Volume:   -1,
	}
	if playing.Volume != nil && !playing.Volume.Muted {
		state.Volume = playing.Volume.Volume
	}
	return state, nil
}

func speakable(name string) string {
	name = strings.ReplaceAll(name, "&", " and ")
	name = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || r == '\'' || r == '-' {
			return r
		}
		return ' '
	}, name)
	return strings.Join(strings.Fields(name), " ")
}

func Echos(devices []Device) map[string][2]Device {
	online := map[string]Device{}
	for _, device := range devices {
		if device.Online {
			online[device.Serial] = device
		}
	}
	echos := map[string][2]Device{}
	for _, device := range devices {
		if !device.Online || !device.PlaysMusicSkills() {
			continue
		}
		through := device
		if len(device.Members) > 0 {
			found := false
			for _, serial := range device.Members {
				if through, found = online[serial]; found {
					break
				}
			}
			if !found {
				continue
			}
		}
		echos[device.Serial] = [2]Device{device, through}
	}
	return echos
}
