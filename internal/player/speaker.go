package player

import (
	"context"
	"errors"
)

var ErrByVoice = errors.New("this speaker can only be started by voice")

type Speaker interface {
	Start(ctx context.Context) error
	Skip(ctx context.Context) error
	Pause(ctx context.Context) error
	Resume(ctx context.Context) error
	SetVolume(ctx context.Context, volume int) error
}

type ByVoice struct{}

func (ByVoice) Start(context.Context) error          { return ErrByVoice }
func (ByVoice) Skip(context.Context) error           { return ErrByVoice }
func (ByVoice) Pause(context.Context) error          { return ErrByVoice }
func (ByVoice) Resume(context.Context) error         { return ErrByVoice }
func (ByVoice) SetVolume(context.Context, int) error { return ErrByVoice }
