package covers

import (
	"bytes"
	"context"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/maple"
	"github.com/Maple-Development/maple-alexa/internal/songs"
)

const id = "00000000-0000-4000-8000-000000000001"

func setup(t *testing.T) *Covers {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg isn't installed")
	}
	folder := t.TempDir()
	store, err := songs.Open(filepath.Join(folder, "songs"), 100<<20)
	if err != nil {
		t.Fatal(err)
	}
	c := &Covers{FFmpeg: ffmpeg, Folder: filepath.Join(folder, "covers"), Store: store}
	if err := c.Open(); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c *Covers) save(t *testing.T, picture string) {
	t.Helper()
	arguments := []string{"-v", "error", "-f", "lavfi", "-i", "sine=440:d=1"}
	if picture != "" {
		arguments = append(arguments, "-f", "lavfi", "-i", "color=red:s="+picture, "-map", "0:a", "-map", "1:v", "-frames:v", "1", "-c:v", "png", "-disposition:v", "attached_pic")
	}
	path := filepath.Join(t.TempDir(), "song.mp3")
	if err := exec.Command(c.FFmpeg, append(arguments, "-c:a", "libmp3lame", path)...).Run(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	slot, err := c.Store.Reserve(int64(len(data)), songs.Unwanted)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = slot.Write(data)
	if err := slot.Save(maple.Track{ID: id}, "mp3"); err != nil {
		t.Fatal(err)
	}
	c.Arrived()
}

func TestMakesEverySize(t *testing.T) {
	c := setup(t)
	go func() {
		time.Sleep(200 * time.Millisecond)
		c.save(t, "900x500")
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for size, pixels := range map[Size]int{Small: 128, Medium: 256, Large: 480} {
		data, err := c.Get(ctx, id, size)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := jpeg.DecodeConfig(bytes.NewReader(data)); err != nil || got.Width != pixels || got.Height != pixels || len(data) > 60_000 {
			t.Errorf("%s is %+v and %d bytes, %v", size, got, len(data), err)
		}
	}
}

func TestSongsWithoutACover(t *testing.T) {
	c := setup(t)
	c.save(t, "")
	for range 2 {
		if data, err := c.Get(t.Context(), id, Small); err != nil || len(data) != 0 {
			t.Errorf("got %d bytes, %v", len(data), err)
		}
	}
}

func TestMakesThemAheadOfTime(t *testing.T) {
	c := setup(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	c.save(t, "300x300")
	for range 100 {
		if c.made(id) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if data, err := os.ReadFile(c.path(id, Small)); err != nil || len(data) == 0 {
		t.Errorf("the cover wasn't ready: %v", err)
	}
	cancel()
	<-done
	empty, err := songs.Open(t.TempDir(), 100)
	if err != nil {
		t.Fatal(err)
	}
	c.Store = empty
	if err := c.Open(); err != nil || c.made(id) {
		t.Errorf("kept a cover for a missing song, %v", err)
	}
}
