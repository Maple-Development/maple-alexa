package covers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/songs"
)

type Size string

const (
	Small  Size = "128"
	Medium Size = "256"
	Large  Size = "480"

	together  = 2
	makeTime  = 20 * time.Second
	yieldFor  = 200 * time.Millisecond
	lookEvery = 250 * time.Millisecond
)

var sizes = []Size{Small, Medium, Large}

type Covers struct {
	FFmpeg string
	Folder string
	Store  *songs.Store

	slots   chan struct{}
	poke    chan struct{}
	waiting atomic.Int32
}

func (c *Covers) Open() error {
	c.slots, c.poke = make(chan struct{}, together), make(chan struct{}, 1)
	if err := os.MkdirAll(c.Folder, 0o700); err != nil {
		return err
	}
	files, err := os.ReadDir(c.Folder)
	if err != nil {
		return err
	}
	for _, file := range files {
		id, _, _ := strings.Cut(strings.TrimSuffix(file.Name(), ".jpg"), "_")
		if _, ok := c.Store.Get(id); !ok && strings.HasSuffix(file.Name(), ".jpg") {
			_ = os.Remove(filepath.Join(c.Folder, file.Name()))
		}
	}
	return nil
}

func (c *Covers) path(id string, size Size) string {
	return filepath.Join(c.Folder, id+"_"+string(size)+".jpg")
}

func (c *Covers) made(id string) bool {
	_, err := os.Stat(c.path(id, Large))
	return err == nil
}

func (c *Covers) Arrived() {
	select {
	case c.poke <- struct{}{}:
	default:
	}
}

func (c *Covers) Run(ctx context.Context) {
	for {
		for _, song := range c.Store.List() {
			for c.waiting.Load() > 0 && ctx.Err() == nil {
				time.Sleep(yieldFor)
			}
			if ctx.Err() != nil {
				return
			}
			if !c.made(song.ID) {
				if err := c.make(ctx, song); err != nil {
					slog.Debug("couldn't get a cover", "title", song.Title, "error", err)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-c.poke:
		}
	}
}

func (c *Covers) Get(ctx context.Context, id string, size Size) ([]byte, error) {
	c.waiting.Add(1)
	defer c.waiting.Add(-1)
	song, ok := c.Store.Get(id)
	for !ok {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lookEvery):
		}
		song, ok = c.Store.Get(id)
	}
	if !c.made(id) {
		if err := c.make(ctx, song); err != nil {
			return nil, err
		}
	}
	return os.ReadFile(c.path(id, size))
}

func (c *Covers) make(ctx context.Context, song songs.Song) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case c.slots <- struct{}{}:
	}
	defer func() { <-c.slots }()
	if c.made(song.ID) {
		return nil
	}
	folder, err := os.MkdirTemp(c.Folder, ".making-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(folder)
	split := fmt.Sprintf("[0:v:0]split=%d", len(sizes))
	scale, outputs := "", []string{}
	for _, size := range sizes {
		split += "[in" + string(size) + "]"
		scale += fmt.Sprintf(";[in%s]scale=%s:%s:force_original_aspect_ratio=increase,crop=%s:%s[out%s]", size, size, size, size, size, size)
		outputs = append(outputs, "-map", "[out"+string(size)+"]", "-frames:v", "1", "-pix_fmt", "yuvj420p", "-q:v", "4", "-update", "1", filepath.Join(folder, string(size)+".jpg"))
	}
	making, cancel := context.WithTimeout(ctx, makeTime)
	defer cancel()
	arguments := append([]string{"-nostdin", "-v", "error", "-threads", "1", "-i", c.Store.Path(song), "-filter_complex", split + scale}, outputs...)
	failed := exec.CommandContext(making, c.FFmpeg, arguments...).Run()
	if making.Err() != nil {
		return making.Err()
	}
	if _, stopped := errors.AsType[*exec.ExitError](failed); failed != nil && !stopped {
		return failed
	}
	for _, size := range sizes {
		from := filepath.Join(folder, string(size)+".jpg")
		if failed != nil {
			if err := os.WriteFile(from, nil, 0o600); err != nil {
				return err
			}
		}
		if err := os.Rename(from, c.path(song.ID, size)); err != nil {
			return err
		}
	}
	return nil
}
