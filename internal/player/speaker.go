package player

import (
	"context"
	"errors"
	"time"
)

var ErrByVoice = errors.New("this speaker can only be started by voice")

type Speaker interface {
	Start(ctx context.Context) error
	Skip(ctx context.Context) error
	Pause(ctx context.Context) error
	Resume(ctx context.Context) error
	SetVolume(ctx context.Context, volume int) error
}

type State struct {
	Playing  bool
	Paused   bool
	Title    string
	Position time.Duration
	Length   time.Duration
	Volume   int
}

type Watched interface {
	State(ctx context.Context) (State, error)
}

type ByVoice struct{}

func (ByVoice) Start(context.Context) error          { return ErrByVoice }
func (ByVoice) Skip(context.Context) error           { return ErrByVoice }
func (ByVoice) Pause(context.Context) error          { return ErrByVoice }
func (ByVoice) Resume(context.Context) error         { return ErrByVoice }
func (ByVoice) SetVolume(context.Context, int) error { return ErrByVoice }
