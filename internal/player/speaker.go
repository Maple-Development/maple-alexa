package player

import (
	"context"
	"sync"
	"time"

	"github.com/Cattn/maple-alexa/internal/songs"
)

type Speaker interface {
	Play(ctx context.Context, song songs.Song, path string, at time.Duration) error
	Pause(ctx context.Context) error
	SetVolume(ctx context.Context, volume int) error
	OnFinished(handler func(id string))
}

type Silent struct {
	mu       sync.Mutex
	timer    *time.Timer
	finished func(id string)
}

func (s *Silent) OnFinished(handler func(id string)) {
	s.finished = handler
}

func (s *Silent) Play(_ context.Context, song songs.Song, _ string, at time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop()
	left := time.Duration(song.Duration*float64(time.Second)) - at
	s.timer = time.AfterFunc(max(left, time.Second), func() { s.finished(song.ID) })
	return nil
}

func (s *Silent) Pause(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop()
	return nil
}

func (s *Silent) SetVolume(context.Context, int) error {
	return nil
}

func (s *Silent) stop() {
	if s.timer != nil {
		s.timer.Stop()
	}
}
